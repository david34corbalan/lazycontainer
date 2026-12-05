package image

import (
	"errors"
	"strings"
	"testing"
)

const (
	d1 = "694479177966d0f1a3b5c7e9a1b3c5d7e9f1a3b5c7d9e1f3a5b7c9d1e3f5a7b9"
	d2 = "ace49ce840eaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
)

func entry(name, id string) string {
	return `{"configuration":{"creationDate":"2026-12-04T01:22:23Z","descriptor":{"digest":"sha256:` + id +
		`","mediaType":"x","size":1},"name":"` + name + `"},"id":"` + id + `","variants":[]}`
}

func TestParseListNameTagAndDangling(t *testing.T) {
	cases := []struct {
		ref      string
		name     string
		tag      string
		dangling bool
	}{
		{"docker.io/library/alpine:latest", "alpine", "latest", false},
		{"docker.io/library/alpine@sha256:" + d1, "alpine", "<none>", true},
		{"ghcr.io/apple/x/y:1", "ghcr.io/apple/x/y", "1", false},
		{"docker.io/valkey/valkey:8-alpine", "valkey/valkey", "8-alpine", false},
		{"docker.io/library/alpine:3.20@sha256:" + d1, "alpine", "3.20", false},
		{"localhost:5000/app:1", "localhost:5000/app", "1", false},
		{"localhost:5000/app", "localhost:5000/app", "<none>", true},
		{"localhost:5000/app@sha256:" + d1, "localhost:5000/app", "<none>", true},
		{"app:latest", "app", "latest", false},
	}
	for _, c := range cases {
		images, err := ParseList([]byte("[" + entry(c.ref, d1) + "]"))
		if err != nil || len(images) != 1 {
			t.Fatalf("%s: err=%v images=%v", c.ref, err, images)
		}
		got := images[0]
		if got.Name != c.name || got.Tag != c.tag || got.Dangling != c.dangling || got.Reference != c.ref {
			t.Errorf("%s: got %+v, want name=%q tag=%q dangling=%v", c.ref, got, c.name, c.tag, c.dangling)
		}
	}
}

func TestParseListDigestIsFirst12HexChars(t *testing.T) {
	images, err := ParseList([]byte("[" + entry("docker.io/library/alpine:latest", d1) + "]"))
	if err != nil || images[0].Digest != "694479177966" {
		t.Fatalf("digest = %q err=%v", images[0].Digest, err)
	}
}

func TestParseListKeepsCLIOrder(t *testing.T) {
	raw := "[" + entry("b:1", d2) + "," + entry("a:1", d1) + "," + entry("docker.io/library/c@sha256:"+d1, d1) + "]"
	images, err := ParseList([]byte(raw))
	if err != nil || len(images) != 3 {
		t.Fatalf("err=%v images=%v", err, images)
	}
	for i, want := range []string{"b", "a", "c"} {
		if images[i].Name != want {
			t.Errorf("image %d = %q, want %q", i, images[i].Name, want)
		}
	}
}

func TestParseListEmptyAndInvalid(t *testing.T) {
	images, err := ParseList([]byte("[]"))
	if err != nil || len(images) != 0 {
		t.Errorf("empty list: images=%v err=%v", images, err)
	}
	if _, err := ParseList([]byte("not json")); err == nil {
		t.Error("invalid JSON must fail")
	}
}

func TestDeleteErrorUsesCLIMessage(t *testing.T) {
	boom := errors.New("exit status 1")
	if err := deleteError([]byte("Error: image not found\n"), boom); err == nil || err.Error() != "Error: image not found" {
		t.Errorf("with output: %v", err)
	}
	if err := deleteError(nil, boom); err == nil || !strings.Contains(err.Error(), "exit status 1") {
		t.Errorf("without output: %v", err)
	}
	if err := deleteError([]byte("ref\n"), nil); err != nil {
		t.Errorf("success must be nil, got %v", err)
	}
}
