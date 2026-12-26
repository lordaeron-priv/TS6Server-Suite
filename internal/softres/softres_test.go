package softres

import "testing"

func TestParseID(t *testing.T) {
	cases := map[string]string{
		"zbqYRRRb":                               "zbqYRRRb",
		"  zbqYRRRb ":                            "zbqYRRRb",
		"https://softres.it/raid/zbqYRRRb":       "zbqYRRRb",
		"https://softres.it/raid/zbqYRRRb?x=1":   "zbqYRRRb",
		"https://softres.it/raid/zbqYRRRb#sec":   "zbqYRRRb",
		"softres.it/raid/zbqYRRRb":               "zbqYRRRb",
		"":                                       "",
		"z":                                      "",
		"zbqYRRRbb":                              "", // 9 Zeichen
		"https://softres.it/raid/zbqYR RB":       "",
		"https://example.com/raid/abcd1234":      "abcd1234", // Host egal
		"https://softres.it/other/zbqYRRRb":      "",
		"https://softres.it/raid/zbqYRRRb/extra": "zbqYRRRb", // nur ID-Teil
	}
	for in, want := range cases {
		if got := ParseID(in); got != want {
			t.Errorf("ParseID(%q) = %q, want %q", in, got, want)
		}
	}
}
