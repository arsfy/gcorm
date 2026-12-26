package dbflags

import (
	"slices"
	"strings"
	"testing"
)

func TestParseDatabaseFlags(t *testing.T) {
	var url string
	var dryRun bool
	var adopt []string
	f := Flags{
		Values:   map[string]*string{"--url": &url, "-u": &url},
		Switches: map[string]*bool{"--dry-run": &dryRun},
		Repeated: map[string]*[]string{"--adopt": &adopt},
	}
	for _, args := range [][]string{
		{"--urll", "secret"}, {"--url", "--dry-run"}, {"--url", "-u"}, {"--url="},
		{"--url=secret", "-u", "other"}, {"--dry-run=false"}, {"secret"},
	} {
		if err := f.Parse(args); err == nil || strings.Contains(err.Error(), "secret") {
			t.Fatalf("%q: %v", args, err)
		}
	}
	if err := f.Parse([]string{"--url=file:test?mode=memory", "--dry-run", "--adopt", "A", "--adopt=B"}); err != nil {
		t.Fatal(err)
	}
	if url != "file:test?mode=memory" || !dryRun || !slices.Equal(adopt, []string{"A", "B"}) {
		t.Fatalf("got %q, %v, %q", url, dryRun, adopt)
	}
}
