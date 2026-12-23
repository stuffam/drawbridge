package main

import (
	"bytes"
	"errors"
	"log/slog"
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/stuffam/drawbridge/internal/lan"
)

// One failed read doesn't take the clients' global addresses away, but a read that finds no
// prefix does.
func TestDetectGlobalKeepsTheLastGoodAnswer(t *testing.T) {
	var logged bytes.Buffer
	var found []lan.GlobalPrefix
	var readErr error
	global := detectGlobal(slog.New(slog.NewTextHandler(&logged, nil)), func() ([]lan.GlobalPrefix, error) {
		return found, readErr
	})
	good := []lan.GlobalPrefix{{Interface: "eth0", Prefix: netip.MustParsePrefix("2001:db8:1234:5600::/64")}}
	for _, step := range []struct {
		name  string
		found []lan.GlobalPrefix
		err   error
		want  []lan.GlobalPrefix
	}{
		{"an error before any answer", nil, errors.New("interrupted"), nil},
		{"an answer", good, nil, good},
		{"an error after it", nil, errors.New("interrupted"), good},
		{"no prefix", nil, nil, nil},
		{"an error after that", nil, errors.New("interrupted"), nil},
	} {
		logged.Reset()
		found, readErr = step.found, step.err
		if got := global(); !slices.Equal(got, step.want) {
			t.Errorf("%s: %v, want %v", step.name, got, step.want)
		}
		if warned := strings.Contains(logged.String(), "interrupted"); warned != (step.err != nil) {
			t.Errorf("%s: logged %q", step.name, logged.String())
		}
	}
}
