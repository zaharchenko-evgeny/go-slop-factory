package cli

import "testing"

func TestIsStopKey(t *testing.T) {
	cases := []struct {
		name string
		buf  []byte
		want bool
	}{
		{"bare esc", []byte{0x1b}, true},
		{"ctrl-c", []byte{0x03}, true},
		{"arrow up", []byte{0x1b, '[', 'A'}, false},
		{"letter q", []byte{'q'}, false},
		{"empty", nil, false},
	}
	for _, tc := range cases {
		if got := isStopKey(tc.buf); got != tc.want {
			t.Errorf("%s: isStopKey(%x) = %v, want %v", tc.name, tc.buf, got, tc.want)
		}
	}
}
