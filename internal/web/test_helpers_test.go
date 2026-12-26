package web

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
)

type httptestRecorder = httptest.ResponseRecorder

func newRecorder() *httptest.ResponseRecorder { return httptest.NewRecorder() }

func newTestRequest(method, target string, body io.Reader, remote string) *http.Request {
	req := httptest.NewRequest(method, target, body)
	req.RemoteAddr = remote
	return req
}

var _ = strings.NewReader
