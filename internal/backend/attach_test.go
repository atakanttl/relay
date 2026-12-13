package backend

import (
	"strings"
	"testing"

	"github.com/atakanttl/relay/internal/config"
	"github.com/atakanttl/relay/internal/state"
)

func TestFindDetachOffset(t *testing.T) {
	cases := []struct {
		name  string
		input []byte
		want  int
	}{
		{"legacy ctrl+q", []byte{0x11}, 0},
		{"legacy ctrl+backslash", []byte{0x1c}, 0},
		{"prefixed legacy ctrl+q", []byte{'a', 'b', 0x11}, 2},
		{"kitty ctrl+q", []byte("\x1b[113;5u"), 0},
		{"kitty ctrl+q with event type", []byte("\x1b[113;5:1u"), 0},
		{"kitty ctrl+q with shifted key", []byte("\x1b[113:81;5u"), 0},
		{"kitty ctrl+Q", []byte("\x1b[81;5u"), 0},
		{"kitty ctrl+backslash", []byte("\x1b[92;5u"), 0},
		{"xterm modifyOtherKeys ctrl+q", []byte("\x1b[27;5;113~"), 0},
		{"normal text", []byte("hello q world"), -1},
		{"arrow key", []byte("\x1b[A"), -1},
		{"kitty ctrl+c", []byte("\x1b[99;5u"), -1},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := findDetachOffset(tc.input); got != tc.want {
				t.Fatalf("findDetachOffset(%q) = %d, want %d", tc.input, got, tc.want)
			}
		})
	}
}

func TestBuildHeadlessAttachArgs(t *testing.T) {
	cfg := config.DefaultConfig()
	cases := []struct {
		brand     string
		model     string
		effort    string
		wantFlag  string
		wantValue string
	}{
		{"pi", "anthropic/claude-haiku-5-5", "medium", "--session-id", "sid-1"},
		{"codex", "gpt-6-luna", "low", "resume", "sid-2"},
		{"claude", "haiku", "high", "--resume", "sid-3"},
		{"agy", "gemini-4-neon-high", "high", "--conversation", "sid-4"},
		{"opencode", "opencode-go/glm-5.3", "", "--session", "sid-5"},
	}
	for _, tc := range cases {
		sess := &state.Session{
			Name:      "test-" + tc.brand,
			Brand:     tc.brand,
			Model:     tc.model,
			Effort:    tc.effort,
			Backend:   "headless",
			SessionID: tc.wantValue,
		}
		bin, args, _, err := buildHeadlessAttachArgs(cfg.Brands[tc.brand], sess)
		if err != nil {
			t.Fatalf("%s: unexpected err: %v", tc.brand, err)
		}
		if bin == "" {
			t.Fatalf("%s: empty bin", tc.brand)
		}
		joined := strings.Join(args, " ")
		if !strings.Contains(joined, tc.wantFlag+" "+tc.wantValue) {
			t.Fatalf("%s: args %q missing %q", tc.brand, joined, tc.wantFlag+" "+tc.wantValue)
		}
	}

	// Headless pi with a private TranscriptPath must resume via --session <path>, not --session-id.
	piWithTranscript := &state.Session{
		Name:           "pi-transcript",
		Brand:          "pi",
		Model:          "anthropic/claude-haiku-5-5",
		Effort:         "high",
		Backend:        "headless",
		SessionID:      "relay-12345",
		TranscriptPath: "/tmp/relay/transcripts/pi-transcript-gen.jsonl",
	}
	_, piArgs, _, err := buildHeadlessAttachArgs(cfg.Brands["pi"], piWithTranscript)
	if err != nil {
		t.Fatalf("pi with transcript: unexpected err: %v", err)
	}
	piJoined := strings.Join(piArgs, " ")
	if !strings.Contains(piJoined, "--session /tmp/relay/transcripts/pi-transcript-gen.jsonl") {
		t.Fatalf("pi with transcript: args %q missing --session <TranscriptPath>", piJoined)
	}
	if strings.Contains(piJoined, "--session-id") {
		t.Fatalf("pi with transcript: args %q must not pass --session-id", piJoined)
	}

	// Headless pi with TranscriptPath and empty SessionID must still attach cleanly.
	piTranscriptOnly := &state.Session{
		Name:           "pi-transcript-only",
		Brand:          "pi",
		Model:          "anthropic/claude-haiku-5-5",
		Backend:        "headless",
		TranscriptPath: "/tmp/relay/transcripts/pi-only.jsonl",
	}
	if _, _, _, err := buildHeadlessAttachArgs(cfg.Brands["pi"], piTranscriptOnly); err != nil {
		t.Fatalf("pi transcript-only: unexpected err: %v", err)
	}

	// Missing session ID must fail cleanly.
	if _, _, _, err := buildHeadlessAttachArgs(cfg.Brands["pi"], &state.Session{Name: "empty", Brand: "pi"}); err == nil {
		t.Fatalf("expected error when SessionID is empty")
	}
}

func TestDetachScannerSplitReads(t *testing.T) {
	seq := []byte("hello\x1b[113;5uworld")
	for split := 1; split < len(seq); split++ {
		var sc detachScanner
		fwd1, det1 := sc.Feed(seq[:split])
		var fwd2 []byte
		var det2 bool
		if !det1 {
			fwd2, det2 = sc.Feed(seq[split:])
		}
		if !det1 && !det2 {
			t.Fatalf("split=%d: failed to detect split Kitty Ctrl+Q sequence", split)
		}
		got := string(append(fwd1, fwd2...))
		if got != "hello" {
			t.Fatalf("split=%d: forwarded %q, want %q", split, got, "hello")
		}
	}
}
