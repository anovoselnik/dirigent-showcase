package commandcenter

import "testing"

func TestKeyboardSequencesDoNotExecuteTheirContents(t *testing.T) {
	for _, tt := range []struct{ input, want string }{
		{"jkf", "jkf"}, {"\x1b[A\x1b[B", "kj"}, {"\x1b[5~\x1b[6~", "ud"},
		{"\x1bOP", ""}, {"\x1b[1;2X", ""}, {"\x1b[200~pXycqr\x1b[201~j", "j"},
		{"\x1b[200~\x1b[A\x1b[201~k", "k"}, {"\x1b", ""},
	} {
		var d keyDecoder
		var got []byte
		for _, key := range []byte(tt.input) {
			if decoded, ok := d.read(key); ok {
				got = append(got, decoded)
			}
		}
		if string(got) != tt.want {
			t.Errorf("%q decoded to %q; want %q", tt.input, got, tt.want)
		}
	}
}
