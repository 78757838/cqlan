package gateway

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func newHTTPServer(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"schema":"cqlan/routes/v1","site":"home","rev":7,"routes":["192.168.200.7/24","10.9.0.5/16"],"extra":"ignored"}`))
	}))
}
