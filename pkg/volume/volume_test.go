package volume

import (
	"errors"
	"strings"
	"testing"
)

const realList = `[{"configuration":{"creationDate":"2026-12-05T21:14:04Z","driver":"local","format":"ext4","labels":{"env":"dev"},"name":"pgdata","options":{},"sizeInBytes":549755813888,"source":"/Users/me/Library/volumes/pgdata/volume.img"},"id":"pgdata"},` +
	`{"configuration":{"creationDate":"2026-12-06T10:00:00Z","driver":"local","format":"ext4","labels":{},"name":"cache","options":{},"sizeInBytes":1024,"source":"/Users/me/Library/volumes/cache/volume.img"},"id":"cache"}]`

func TestParseListFieldsAndOrder(t *testing.T) {
	vols, err := ParseList([]byte(realList))
	if err != nil || len(vols) != 2 {
		t.Fatalf("err=%v vols=%v", err, vols)
	}
	v := vols[0]
	if v.Name != "pgdata" || v.Driver != "local" || v.Format != "ext4" || v.CapacityBytes != 549755813888 ||
		v.Created != "2026-12-05T21:14:04Z" || v.Source != "/Users/me/Library/volumes/pgdata/volume.img" || v.Labels["env"] != "dev" {
		t.Errorf("first volume = %+v", v)
	}
	if vols[1].Name != "cache" || vols[1].CapacityBytes != 1024 || len(vols[1].Labels) != 0 {
		t.Errorf("second volume = %+v", vols[1])
	}
}

func TestParseListEmptyAndInvalid(t *testing.T) {
	vols, err := ParseList([]byte(`[]`))
	if err != nil || len(vols) != 0 {
		t.Errorf("empty: err=%v vols=%v", err, vols)
	}
	if _, err := ParseList([]byte(`nope`)); err == nil {
		t.Error("invalid JSON must fail")
	}
}

func TestParseListFallsBackToIDWhenNameMissing(t *testing.T) {
	vols, err := ParseList([]byte(`[{"configuration":{},"id":"only-id"}]`))
	if err != nil || len(vols) != 1 || vols[0].Name != "only-id" {
		t.Errorf("err=%v vols=%+v", err, vols)
	}
}

func TestDeleteRejectsInvalidArguments(t *testing.T) {
	// all of these must fail before any CLI is run
	cases := map[string][]string{
		"no names":      nil,
		"empty name":    {""},
		"flag":          {"-x"},
		"all flag":      {"--all"},
		"ok then flag":  {"good", "-a"},
		"ok then empty": {"good", ""},
	}
	for name, names := range cases {
		if err := Delete(names...); err == nil {
			t.Errorf("%s: Delete(%q) returned nil, want an error", name, names)
		}
	}
}

func TestCheckDeleteOutput(t *testing.T) {
	inUse := "Error: failed to delete volume 'pgdata': volume 'pgdata' is currently in use and cannot be accessed by another container, or deleted\n"
	cases := []struct {
		name string
		out  string
		err  error
		want string // "" means nil error
	}{
		{"success with empty output", "", nil, ""},
		{"success printing the name", "pgdata\n", nil, ""},
		{"failure text with exit code 0", inUse, nil, strings.TrimSpace(inUse)},
		{"failure text with exit code 1", inUse, errors.New("exit status 1"), strings.TrimSpace(inUse)},
		{"delete failed marker", "delete failed for one or more volumes: \nfailed to delete volume 'a': boom\n", nil, "failed to delete volume 'a': boom"},
		{"delete failed marker only", "  delete failed for one or more volumes:  \n", nil, "delete failed for one or more volumes:"},
		{"exit error with message", "something odd\n", errors.New("exit status 1"), "something odd"},
		{"exit error without output", "", errors.New("exit status 1"), "exit status 1"},
	}
	for _, c := range cases {
		err := checkDeleteOutput(c.out, c.err)
		switch {
		case c.want == "" && err != nil:
			t.Errorf("%s: unexpected error %v", c.name, err)
		case c.want != "" && (err == nil || err.Error() != c.want):
			t.Errorf("%s: error = %v, want %q", c.name, err, c.want)
		}
	}
}
