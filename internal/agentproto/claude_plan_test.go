package agentproto

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
)

// Whether the agent asks nobody once its plan is approved is the last mode
// its stream named but plan's own: the one it goes back to.
func TestClaudeBuildsUnasked(t *testing.T) {
	init := func(mode string) string {
		return `{"type":"system","subtype":"init","session_id":"11111111-2222-4333-8444-555555555555","permissionMode":"` + mode + `"}`
	}
	status := func(mode string) string {
		return `{"type":"system","subtype":"status","status":null,"permissionMode":"` + mode + `"}`
	}
	for name, c := range map[string]struct {
		lines []string
		want  bool
	}{
		"nothing named":           {nil, false},
		"plan's own alone":        {[]string{init("plan")}, false},
		"default":                 {[]string{init("default"), status("plan")}, false},
		"changes accepted":        {[]string{init("acceptEdits")}, false},
		"bypass":                  {[]string{init("bypassPermissions")}, true},
		"bypass, then planning":   {[]string{init("bypassPermissions"), status("plan"), init("plan")}, true},
		"bypass, then left":       {[]string{init("bypassPermissions"), status("default"), status("plan")}, false},
		"another event's mode":    {[]string{init("default"), `{"type":"system","subtype":"other","permissionMode":"bypassPermissions"}`}, false},
		"a status without a mode": {[]string{init("bypassPermissions"), `{"type":"system","subtype":"status","status":"compacting"}`}, true},
	} {
		d := NewClaude(&discard{}, strings.NewReader(strings.Join(c.lines, "\n")+"\n"), ClaudeOptions{})
		if err := d.Read(context.Background(), &recorder{}); !errors.Is(err, io.EOF) {
			t.Fatalf("%s: %v", name, err)
		}
		if got := d.BuildsUnasked(); got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}
