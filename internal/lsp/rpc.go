package lsp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/textproto"
	"strconv"
	"sync"
)

// maxMessage bounds a message's declared length, which is allocated up front.
const maxMessage = 64 << 20

// message is an incoming request, a notification when ID is empty, or a reply
// when Method is.
type message struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
	Result json.RawMessage `json:"result"`
	Error  *rpcError       `json:"error"`

	request *request // of a request that can be cancelled
}

type response struct {
	Version string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result"`
}

type failure struct {
	Version string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Error   rpcError        `json:"error"`
}

// outgoing is a request to the client, or a notification when ID is zero.
type outgoing struct {
	Version string `json:"jsonrpc"`
	ID      int    `json:"id,omitempty"`
	Method  string `json:"method"`
	Params  any    `json:"params"`
}

// rpcError is the error of a reply.
type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e rpcError) Error() string { return e.Message }

const (
	codeParseError      = -32700
	codeMethodNotFound  = -32601
	codeInvalidParams   = -32602
	codeInternal        = -32603
	codeNotInitialized  = -32002
	codeCancelled       = -32800
	codeServerCancelled = -32802
	codeContentModified = -32801
	codeRequestFailed   = -32803
)

// request is one from the client that has not been answered.
type request struct {
	id     json.RawMessage
	ctx    context.Context // ends when the client cancels the request
	cancel context.CancelFunc
}

// conn is the connection to the client. It is safe for concurrent use.
type conn struct {
	logger *slog.Logger
	ctx    context.Context // ends with the connection
	stop   context.CancelCauseFunc

	gone chan struct{} // closed when the client will say no more

	writing sync.Mutex
	out     io.Writer

	mu      sync.Mutex
	pending map[string]*request       // by id
	calls   map[string]chan<- message // what the client is asked, by id
	lastID  int
}

func newConn(out io.Writer, logger *slog.Logger) *conn {
	ctx, stop := context.WithCancelCause(context.Background())

	return &conn{
		logger:  logger,
		ctx:     ctx,
		stop:    stop,
		out:     out,
		gone:    make(chan struct{}),
		pending: make(map[string]*request),
		calls:   make(map[string]chan<- message),
	}
}

// read queues the requests and notifications of in. Replies and cancellations
// overtake them.
func (c *conn) read(in *bufio.Reader, queue chan<- message) error {
	defer close(c.gone)

	for {
		m, err := readMessage(in)
		if errors.Is(err, io.EOF) {
			return nil
		}

		bad, undecodable := errors.AsType[rpcError](err)
		if undecodable {
			go c.respond(nil, nil, bad) // as in cancel
			continue
		}

		if err != nil {
			return err
		}

		switch {
		case m.Method == "":
			c.deliver(m)
			continue
		case m.Method == "$/cancelRequest":
			c.cancel(m.Params)
			continue
		case m.ID != nil && m.Method != "initialize" && m.Method != "shutdown":
			m.request = c.admit(m.ID)
		}

		select {
		case queue <- m:
		case <-c.ctx.Done():
			return nil
		}
	}
}

func (c *conn) admit(id json.RawMessage) *request {
	r := &request{id: id}
	r.ctx, r.cancel = context.WithCancel(c.ctx)

	c.mu.Lock()
	defer c.mu.Unlock()

	c.pending[string(id)] = r

	return r
}

// cancel answers a pending request as cancelled. One that has been answered is
// forgotten, so there is nothing to keep.
func (c *conn) cancel(params json.RawMessage) {
	var p struct {
		ID json.RawMessage `json:"id"`
	}

	err := json.Unmarshal(params, &p)
	if err != nil {
		c.logger.Warn("malformed cancellation", "err", err)
		return
	}

	c.mu.Lock()
	r := c.pending[string(p.ID)]
	delete(c.pending, string(p.ID))
	c.mu.Unlock()

	if r == nil {
		return
	}

	r.cancel()

	// Not on the reader, which a client that is slow to read must not stop.
	go c.respond(r.id, nil, rpcError{Code: codeCancelled, Message: "cancelled"})
}

// finish answers r, unless it was cancelled, which answered it.
func (c *conn) finish(r *request, result any, err error) {
	c.mu.Lock()

	open := c.pending[string(r.id)] == r
	if open {
		delete(c.pending, string(r.id))
	}
	c.mu.Unlock()

	r.cancel()

	if open && c.ctx.Err() == nil {
		c.respond(r.id, result, err)
	}
}

func (c *conn) respond(id json.RawMessage, result any, err error) {
	if err == nil {
		c.write(response{Version: "2.0", ID: id, Result: result})
		return
	}

	reply, ok := errors.AsType[rpcError](err)
	if !ok {
		reply = rpcError{Code: codeInternal, Message: err.Error()}
	}

	c.write(failure{Version: "2.0", ID: id, Error: reply})
}

// write sends m, and ends the connection if it cannot. Nothing is sent once it
// has ended: work outlives it.
func (c *conn) write(m any) {
	c.writing.Lock()
	defer c.writing.Unlock()

	if c.ctx.Err() != nil {
		return
	}

	err := writeMessage(c.out, m)
	if err != nil {
		c.stop(err)
	}
}

func (c *conn) notify(method string, params any) {
	c.write(outgoing{Version: "2.0", Method: method, Params: params})
}

// ask sends the client a request, and returns what waits for its reply and
// decodes its result into one that is not nil. The reader must not be what waits.
func (c *conn) ask(method string, params any) (wait func(result any) error) {
	reply := make(chan message, 1)

	c.mu.Lock()
	c.lastID++
	id := c.lastID
	c.calls[strconv.Itoa(id)] = reply
	c.mu.Unlock()

	c.write(outgoing{Version: "2.0", ID: id, Method: method, Params: params})

	decode := func(m message, result any) error {
		if m.Error != nil {
			return fmt.Errorf("%s: %w", method, *m.Error)
		}

		if result == nil {
			return nil
		}

		err := json.Unmarshal(m.Result, result)
		if err != nil {
			return fmt.Errorf("%s: %w", method, err)
		}

		return nil
	}

	return func(result any) error {
		select {
		case m := <-reply:
			return decode(m, result)
		case <-c.gone:
			// It may have answered before it left.
			select {
			case m := <-reply:
				return decode(m, result)
			default:
				return fmt.Errorf("%s: the client left without answering", method)
			}
		case <-c.ctx.Done():
			return context.Cause(c.ctx)
		}
	}
}

func (c *conn) deliver(m message) {
	c.mu.Lock()
	defer c.mu.Unlock()

	reply := c.calls[string(m.ID)]
	if reply != nil {
		reply <- m

		delete(c.calls, string(m.ID))
	}
}

// readMessage returns io.EOF when in ends between messages, and an rpcError for
// a message that was read whole and cannot be decoded.
func readMessage(in *bufio.Reader) (message, error) {
	var m message

	header, err := textproto.NewReader(in).ReadMIMEHeader()
	if err != nil {
		if errors.Is(err, io.EOF) && len(header) == 0 {
			return m, io.EOF
		}

		return m, fmt.Errorf("read a header: %w", err)
	}

	length, err := strconv.Atoi(header.Get("Content-Length"))
	if err != nil || length < 0 || length > maxMessage {
		return m, fmt.Errorf("bad Content-Length %q", header.Get("Content-Length"))
	}

	body := make([]byte, length)

	_, err = io.ReadFull(in, body)
	if err != nil {
		return m, fmt.Errorf("read a message: %w", err)
	}

	err = json.Unmarshal(body, &m)
	if err != nil {
		return m, rpcError{Code: codeParseError, Message: "decode a message: " + err.Error()}
	}

	return m, nil
}

func writeMessage(out io.Writer, m any) error {
	body, err := json.Marshal(m)
	if err != nil {
		return fmt.Errorf("encode a message: %w", err)
	}

	_, err = fmt.Fprintf(out, "Content-Length: %d\r\n\r\n%s", len(body), body)
	if err != nil {
		return fmt.Errorf("write a message: %w", err)
	}

	return nil
}
