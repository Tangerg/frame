package mcp

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/Tangerg/frame"
	"github.com/Tangerg/go-sdk/jsonrpc"
)

func observeHTTPRequest(request *http.Request) (*httpToolResult, error) {
	projection, _ := request.Context().Value(toolResultProjectionKey{}).(*toolResultProjection)
	if projection == nil {
		return nil, nil
	}
	// The SDK's POST body is replayable in memory. Inspect its identity without
	// altering the dispatch or the SDK transport's private session state.
	if request.GetBody == nil {
		return nil, fmt.Errorf("%w: mcp tool request has no inspectable body", frame.ErrInvalid)
	}
	body, err := request.GetBody()
	if err != nil {
		return nil, err
	}
	defer body.Close()
	data, err := io.ReadAll(body)
	if err != nil {
		return nil, err
	}
	message, err := jsonrpc.DecodeMessage(data)
	if err != nil {
		return nil, err
	}
	call, ok := message.(*jsonrpc.Request)
	if !ok || !call.IsCall() || call.Method != callToolMethod {
		return nil, nil
	}
	return &httpToolResult{id: call.ID, projection: projection}, nil
}

type httpToolResult struct {
	io.ReadCloser
	id         jsonrpc.ID
	projection *toolResultProjection
	stream     bool
	maximum    int
	frameBytes int
	line       []byte
	payload    []byte
	hasData    bool
	eventName  string
}

func (r *httpToolResult) attach(response *http.Response, mediaType string, maximum int64) {
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return
	}
	r.ReadCloser = response.Body
	r.stream, r.maximum = mediaType == eventStreamMediaType, int(maximum)
	response.Body = r
}

func (r *httpToolResult) Read(buffer []byte) (int, error) {
	n, err := r.ReadCloser.Read(buffer)
	if r.projection == nil {
		return n, err
	}
	if r.stream {
		r.observeStream(buffer[:n], errors.Is(err, io.EOF))
	} else {
		r.payload = append(r.payload, buffer[:n]...)
		if errors.Is(err, io.EOF) {
			r.observeMessage()
		}
	}
	return n, err
}

// This observer frames only the original POST's reply data. The SDK consumes
// the same bytes and alone selects, delivers and completes JSON-RPC messages.
func (r *httpToolResult) observeStream(data []byte, eof bool) {
	for len(data) != 0 && r.projection != nil {
		line, remaining, complete := bytes.Cut(data, []byte{'\n'})
		r.frameBytes += len(line)
		if complete {
			r.frameBytes++
		}
		if r.frameBytes > r.maximum {
			r.projection, r.line, r.payload = nil, nil, nil
			return
		}
		r.line = append(r.line, line...)
		if complete {
			r.observeLine()
		}
		data = remaining
	}
	if eof && r.projection != nil {
		r.observeLine()
		if r.projection != nil {
			r.finishEvent()
		}
	}
}

func (r *httpToolResult) observeLine() {
	line := bytes.TrimRight(r.line, "\r")
	r.line = r.line[:0]
	if len(line) == 0 {
		r.finishEvent()
		return
	}
	field, data, _ := bytes.Cut(line, []byte{':'})
	data = bytes.TrimPrefix(data, []byte{' '})
	switch string(field) {
	case "event":
		r.eventName = string(data)
	case "data":
		if r.hasData {
			r.payload = append(r.payload, '\n')
		}
		r.hasData = true
		r.payload = append(r.payload, data...)
	}
}

func (r *httpToolResult) finishEvent() {
	if r.eventName == "" || r.eventName == "message" {
		r.observeMessage()
	}
	r.frameBytes, r.hasData, r.eventName, r.payload = 0, false, "", r.payload[:0]
}

func (r *httpToolResult) observeMessage() {
	message, err := jsonrpc.DecodeMessage(r.payload)
	if err != nil {
		return
	}
	if response, ok := message.(*jsonrpc.Response); ok && response.ID == r.id {
		r.projection.observe(response.Result)
		r.projection, r.line, r.payload = nil, nil, nil
	}
}
