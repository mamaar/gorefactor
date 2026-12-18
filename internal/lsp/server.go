// Package lsp serves go to definition and find references over the Language
// Server Protocol. It answers for the text of open documents, and learns of
// edits to other files from workspace/didChangeWatchedFiles.
package lsp

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"sync"

	"github.com/mamaar/gorefactor/pkg/navigation"
)

// Serve answers the client on in and out until it sends exit or closes in.
func Serve(in io.Reader, out io.Writer, logger *slog.Logger) error {
	s := &server{out: out, logger: logger, encoding: utf16Encoding, cancelled: make(map[string]bool)}
	queue := make(chan message, 64)
	done := make(chan struct{})

	defer close(done)

	var readErr error

	go func() {
		defer close(queue)

		readErr = s.read(bufio.NewReader(in), queue, done)
	}()

	for m := range queue {
		if m.Method == "exit" && !s.shutdown {
			return errors.New("exit without shutdown")
		}

		if m.Method == "exit" {
			return nil
		}

		err := s.handle(m)
		if err != nil {
			return err
		}
	}

	return readErr
}

// fullSync is the TextDocumentSyncKind for changes that carry the whole text.
const fullSync = 1

// server handles one message at a time, in order.
type server struct {
	out    io.Writer
	logger *slog.Logger

	encoding encoding
	nav      *navigation.Navigator // set by initialize
	shutdown bool

	mu        sync.Mutex
	cancelled map[string]bool // ids of requests not to start
}

// read queues the messages of in, except cancellations, which overtake them.
func (s *server) read(in *bufio.Reader, queue chan<- message, done <-chan struct{}) error {
	for {
		m, err := readMessage(in)
		if errors.Is(err, io.EOF) {
			return nil
		}

		if err != nil {
			return err
		}

		if m.Method == "$/cancelRequest" {
			s.cancel(m.Params)
			continue
		}

		select {
		case queue <- m:
		case <-done:
			return nil
		}
	}
}

func (s *server) cancel(params json.RawMessage) {
	var p struct {
		ID json.RawMessage `json:"id"`
	}

	err := json.Unmarshal(params, &p)
	if err != nil {
		s.logger.Warn("malformed cancellation", "err", err)
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	s.cancelled[string(p.ID)] = true
}

// wasCancelled reports whether the request id was cancelled, and forgets it.
func (s *server) wasCancelled(id json.RawMessage) bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	was := s.cancelled[string(id)]
	delete(s.cancelled, string(id))

	return was
}

func (s *server) handle(m message) error {
	if m.Method == "" {
		return nil // a reply, and nothing is ever asked
	}

	if m.ID == nil {
		err := s.notified(m)
		if err != nil {
			s.logger.Error("notification failed", "method", m.Method, "err", err)
		}

		return nil
	}

	result, err := s.answer(m)
	if err == nil {
		return writeMessage(s.out, response{Version: "2.0", ID: m.ID, Result: result})
	}

	reply, ok := errors.AsType[rpcError](err)
	if !ok {
		reply = rpcError{Code: codeInternal, Message: err.Error()}
	}

	return writeMessage(s.out, failure{Version: "2.0", ID: m.ID, Error: reply})
}

func (s *server) notified(m message) error {
	if s.nav == nil {
		return nil // the protocol has these dropped before initialize
	}

	switch m.Method {
	case "initialized":
		return s.nav.Prepare()
	case "workspace/didChangeWatchedFiles":
		return s.filesChanged(m.Params)
	case "textDocument/didOpen", "textDocument/didChange", "textDocument/didClose":
		return s.documentChanged(m)
	}

	return nil
}

func (s *server) filesChanged(params json.RawMessage) error {
	var p struct {
		Changes []struct {
			URI string `json:"uri"`
		} `json:"changes"`
	}

	err := json.Unmarshal(params, &p)
	if err != nil {
		return fmt.Errorf("params: %w", err)
	}

	var paths []string

	for _, c := range p.Changes {
		path, err := pathOf(c.URI)
		if err == nil { // others are not on disk
			paths = append(paths, path)
		}
	}

	return s.nav.Changed(paths)
}

// documentChanged follows the text of an open document, which each change
// brings in full.
func (s *server) documentChanged(m message) error {
	var p struct {
		TextDocument struct {
			URI  string `json:"uri"`
			Text string `json:"text"` // set by didOpen
		} `json:"textDocument"`
		ContentChanges []struct {
			Text string `json:"text"`
		} `json:"contentChanges"`
	}

	err := json.Unmarshal(m.Params, &p)
	if err != nil {
		return fmt.Errorf("params: %w", err)
	}

	path, err := pathOf(p.TextDocument.URI)
	if err != nil {
		return nil //nolint:nilerr // a document that is no file is in no package
	}

	switch {
	case m.Method == "textDocument/didClose":
		s.nav.Close(path)
	case m.Method == "textDocument/didOpen":
		s.nav.Edit(path, []byte(p.TextDocument.Text))
	case len(p.ContentChanges) > 0:
		s.nav.Edit(path, []byte(p.ContentChanges[len(p.ContentChanges)-1].Text))
	}

	return nil
}

func (s *server) answer(m message) (any, error) {
	if s.wasCancelled(m.ID) {
		return nil, rpcError{Code: codeCancelled, Message: "cancelled"}
	}

	switch m.Method {
	case "initialize":
		return s.initialize(m.Params)
	case "shutdown":
		s.shutdown = true
		return nil, nil //nolint:nilnil // the protocol's result is null
	case "textDocument/definition":
		return s.definition(m.Params)
	case "textDocument/references":
		return s.references(m.Params)
	}

	return nil, rpcError{Code: codeMethodNotFound, Message: "unsupported method " + m.Method}
}

func (s *server) initialize(params json.RawMessage) (any, error) {
	var p struct {
		RootURI          string `json:"rootUri"`
		WorkspaceFolders []struct {
			URI string `json:"uri"`
		} `json:"workspaceFolders"`
		Capabilities struct {
			General struct {
				PositionEncodings []encoding `json:"positionEncodings"`
			} `json:"general"`
		} `json:"capabilities"`
	}

	err := json.Unmarshal(params, &p)
	if err != nil {
		return nil, rpcError{Code: codeInvalidParams, Message: err.Error()}
	}

	uri := p.RootURI
	if len(p.WorkspaceFolders) > 0 {
		uri = p.WorkspaceFolders[0].URI
	}

	root, err := pathOf(uri)
	if err != nil {
		return nil, rpcError{Code: codeInvalidParams, Message: "the workspace folder: " + err.Error()}
	}

	s.nav = navigation.New(root, s.logger)

	if slices.Contains(p.Capabilities.General.PositionEncodings, utf8Encoding) {
		s.encoding = utf8Encoding
	}

	return map[string]any{
		"serverInfo": map[string]any{"name": "gorefactor-lsp"},
		"capabilities": map[string]any{
			"positionEncoding":   s.encoding,
			"textDocumentSync":   map[string]any{"openClose": true, "change": fullSync},
			"definitionProvider": true,
			"referencesProvider": true,
		},
	}, nil
}

// place is where a request points: a file and a byte offset into it.
func (s *server) place(uri string, p position) (path string, offset int, err error) {
	if s.nav == nil {
		return "", 0, rpcError{Code: codeNotInitialized, Message: "not initialized"}
	}

	path, err = pathOf(uri)
	if err != nil {
		return "", 0, rpcError{Code: codeInvalidParams, Message: err.Error()}
	}

	content, err := s.nav.ReadFile(path)
	if err != nil {
		return "", 0, fmt.Errorf("read the file asked about: %w", err)
	}

	offset, err = s.encoding.offset(content, p)

	return path, offset, err
}

type positionParams struct {
	TextDocument struct {
		URI string `json:"uri"`
	} `json:"textDocument"`
	Position position `json:"position"`
	Context  struct {
		IncludeDeclaration bool `json:"includeDeclaration"`
	} `json:"context"`
}

func (s *server) definition(params json.RawMessage) ([]location, error) {
	var p positionParams

	err := json.Unmarshal(params, &p)
	if err != nil {
		return nil, rpcError{Code: codeInvalidParams, Message: err.Error()}
	}

	path, offset, err := s.place(p.TextDocument.URI, p.Position)
	if err != nil {
		return nil, err
	}

	found, err := s.nav.Definition(path, offset)
	if errors.Is(err, navigation.ErrNoIdentifier) {
		return []location{}, nil
	}

	if err != nil {
		return nil, err
	}

	return s.locations(found)
}

func (s *server) references(params json.RawMessage) ([]location, error) {
	var p positionParams

	err := json.Unmarshal(params, &p)
	if err != nil {
		return nil, rpcError{Code: codeInvalidParams, Message: err.Error()}
	}

	path, offset, err := s.place(p.TextDocument.URI, p.Position)
	if err != nil {
		return nil, err
	}

	refs, err := s.nav.References(path, offset)
	if errors.Is(err, navigation.ErrNoIdentifier) {
		return []location{}, nil
	}

	if err != nil {
		return nil, err
	}

	found := refs.Uses
	if p.Context.IncludeDeclaration {
		found = slices.Concat([]navigation.Location{refs.Declaration}, refs.Uses)
	}

	return s.locations(found)
}
