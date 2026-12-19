package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stuffam/drawbridge/internal/wg"
)

// hookBackend lets a test act in the middle of a handler: GET /api/server/status reads the
// device between its two database reads.
type hookBackend struct {
	wg.Backend
	device func() error
}

func (b hookBackend) Device(name string) (wg.Device, error) {
	if err := b.device(); err != nil {
		return wg.Device{}, err
	}
	return b.Backend.Device(name)
}

type logLine struct {
	Level string `json:"level"`
	Msg   string `json:"msg"`
	Err   string `json:"err"`
}

func readLog(t *testing.T, buf *bytes.Buffer) []logLine {
	t.Helper()
	var lines []logLine
	dec := json.NewDecoder(bytes.NewReader(buf.Bytes()))
	for dec.More() {
		var l logLine
		if err := dec.Decode(&l); err != nil {
			t.Fatal(err)
		}
		lines = append(lines, l)
	}
	return lines
}

// A browser that closes the connection or navigates away leaves a handler with a canceled
// context, and the error it fails with isn't a fault in the daemon: it mustn't be an ERROR in
// the journal. A real failure still is, however it coincides with a cancellation.
func TestCanceledRequestIsNotLoggedAsAnError(t *testing.T) {
	boom := errors.New("netlink: boom")
	for _, tc := range []struct {
		name string
		// hook runs inside the handler, with the request's cancel function.
		hook      func(cancel context.CancelFunc) error
		wantError bool
		wantErr   string // the "err" of the ERROR record
	}{
		{"the client goes away", func(cancel context.CancelFunc) error { cancel(); return nil }, false, ""},
		{"a real failure", func(context.CancelFunc) error { return boom }, true, "netlink: boom"},
		{"a real failure as the client goes away", func(cancel context.CancelFunc) error {
			cancel()
			return boom
		}, true, "netlink: boom"},
		{"a canceled context that isn't the request's", func(context.CancelFunc) error {
			return fmt.Errorf("reading the device: %w", context.Canceled)
		}, true, "reading the device: context canceled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logs bytes.Buffer
			logger := slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
			svc := newService(t)
			handler := New(Options{UI: builtUI, Service: svc, Log: logger})
			srv := httptest.NewTLSServer(handler)
			t.Cleanup(srv.Close)
			b, _ := loggedIn(t, svc, srv)
			cookies := b.http.Jar.Cookies(mustURL(t, srv.URL))
			if len(cookies) == 0 {
				t.Fatal("login set no cookie")
			}
			logs.Reset()

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			svc.WG = hookBackend{Backend: svc.WG, device: func() error { return tc.hook(cancel) }}
			req := httptest.NewRequest("GET", "/api/server/status", nil).WithContext(ctx)
			for _, c := range cookies {
				req.AddCookie(c)
			}
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)

			// The request failed in the handler, which is what's under test; a 200 would mean
			// the failure never happened.
			if rec.Code != http.StatusInternalServerError {
				t.Fatalf("status %d, want 500; body %s", rec.Code, rec.Body)
			}
			var body struct{ Error string }
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(body.Error, "journalctl") || strings.Contains(body.Error, "boom") ||
				strings.Contains(body.Error, "canceled") {
				t.Errorf("body error %q: want the generic one, without the internal error", body.Error)
			}

			var errs, loud []logLine
			for _, l := range readLog(t, &logs) {
				if l.Level == slog.LevelError.String() {
					errs = append(errs, l)
				}
				if l.Level != slog.LevelDebug.String() {
					loud = append(loud, l)
				}
			}
			if !tc.wantError {
				if len(loud) != 0 {
					t.Fatalf("a canceled request logged %+v, want nothing above Debug", loud)
				}
				return
			}
			if len(errs) != 1 || errs[0].Msg != "API request failed" || errs[0].Err != tc.wantErr {
				t.Fatalf("ERROR records %+v, want one \"API request failed\" with err %q", errs, tc.wantErr)
			}
		})
	}
}
