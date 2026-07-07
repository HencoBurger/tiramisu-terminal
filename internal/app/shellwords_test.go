package app

import (
	"reflect"
	"testing"
)

func TestSplitCommand(t *testing.T) {
	cases := map[string][]string{
		"bash":                        {"bash"},
		"  python3  -q ":              {"python3", "-q"},
		`bash -lc 'echo hi; ls -la'`:  {"bash", "-lc", "echo hi; ls -la"},
		`ssh -t "my host" tmux`:       {"ssh", "-t", "my host", "tmux"},
		`echo "it's fine"`:            {"echo", "it's fine"},
		`env A='x y' fish`:            {"env", "A=x y", "fish"},
		`docker run -it ubuntu bash`:  {"docker", "run", "-it", "ubuntu", "bash"},
		`weird"quo ted"concat single`: {"weirdquo tedconcat", "single"},
	}
	for in, want := range cases {
		got, err := SplitCommand(in)
		if err != nil {
			t.Errorf("%q: %v", in, err)
			continue
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%q: got %#v want %#v", in, got, want)
		}
	}
}

func TestSplitCommandErrors(t *testing.T) {
	for _, in := range []string{"", "   ", `bash -lc 'unclosed`} {
		if _, err := SplitCommand(in); err == nil {
			t.Errorf("%q should error", in)
		}
	}
}
