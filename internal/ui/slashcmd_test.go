package ui

import "testing"

func TestIsSlashCommandIgnoresAbsolutePaths(t *testing.T) {
	cases := map[string]bool{
		"/":                          true,
		"/help":                      true,
		"/model gpt-5":               true,
		"/image /home/me/a.png":      true,
		"/home/me/shot.png":          false,
		"/Users/me/Desktop/logo.jpg": false,
		"/tmp/x.png fix this":        false,
		"hello":                      false,
	}
	for in, want := range cases {
		if got := isSlashCommand(in); got != want {
			t.Errorf("isSlashCommand(%q) = %v, want %v", in, got, want)
		}
	}
}
