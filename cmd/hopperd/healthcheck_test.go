package main

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"testing"
)

func TestRunHealthcheck(t *testing.T) {
	status := http.StatusOK
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" {
			t.Errorf("path = %s", r.URL.Path)
		}
		w.WriteHeader(status)
	})
	for name, srv := range map[string]*httptest.Server{
		"http":  httptest.NewServer(handler),
		"https": httptest.NewTLSServer(handler), // self-signed
	} {
		t.Run(name, func(t *testing.T) {
			defer srv.Close()
			u, err := url.Parse(srv.URL)
			if err != nil {
				t.Fatal(err)
			}
			port, err := strconv.Atoi(u.Port())
			if err != nil {
				t.Fatal(err)
			}
			status = http.StatusOK
			if err := runHealthcheck(port, name == "https"); err != nil {
				t.Errorf("healthy server: %v", err)
			}
			status = http.StatusServiceUnavailable
			if err := runHealthcheck(port, name == "https"); err == nil {
				t.Error("unhealthy server passed")
			}
		})
	}
}
