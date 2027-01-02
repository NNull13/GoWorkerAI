package tools

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"sync/atomic"
)

// maxReply is how much of the body of an answer is read.
const maxReply = 64 << 10

// Send does a request. With an error, reached says that there was a connection
// by then, so the receiver may have got the request and carried it out.
func Send(client *http.Client, req *http.Request) (res *http.Response, reached bool, err error) {
	var connected atomic.Bool
	trace := &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) { connected.Store(true) }}
	res, err = client.Do(req.WithContext(httptrace.WithClientTrace(req.Context(), trace)))
	return res, connected.Load(), err
}

// ReadReply returns the start of the body of res. A body that is cut is an error,
// because nobody can tell what the receiver did. So is a 5xx that is too long to
// read to its end, which can come from a gateway.
func ReadReply(res *http.Response) ([]byte, error) {
	// One byte more tells a body that fills the limit from one that goes past it.
	body, err := io.ReadAll(io.LimitReader(res.Body, maxReply+1))
	if err == nil && len(body) > maxReply && res.StatusCode >= http.StatusInternalServerError {
		err = errors.New("the rest was not read")
	}
	body = body[:min(len(body), maxReply)]
	if err != nil {
		return body, fmt.Errorf("the answer %s is not complete: %w", res.Status, err)
	}
	return body, nil
}
