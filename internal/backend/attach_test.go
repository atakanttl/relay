package backend

import "testing"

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
