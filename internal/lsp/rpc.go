package lsp

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/textproto"
	"strconv"
)

// maxMessage bounds a message's declared length, which is allocated up front.
const maxMessage = 64 << 20

// message is an incoming request, or a notification when ID is empty.
type message struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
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

// rpcError is the error of a reply.
type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e rpcError) Error() string { return e.Message }

const (
	codeMethodNotFound = -32601
	codeInvalidParams  = -32602
	codeInternal       = -32603
	codeNotInitialized = -32002
	codeCancelled      = -32800
)

// readMessage returns io.EOF when in ends between messages.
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
		return m, fmt.Errorf("decode a message: %w", err)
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
