package container

import (
	"reflect"
	"testing"
)

func entryWithMounts(id string, mounts string) string {
	return `{"status":{"state":"running","startedDate":"2026-01-01T00:00:00Z"},"configuration":{"id":"` + id +
		`","labels":{},"image":{"reference":"img"},"mounts":[` + mounts + `]}}`
}

func vol(dest, name string) string {
	return `{"destination":"` + dest + `","type":{"volume":{"name":"` + name + `","format":"ext4","cache":{"on":{}},"sync":{"full":{}}}}}`
}

const (
	bindMount = `{"destination":"/src","type":{"virtiofs":{}},"source":"/Users/me/src","options":[]}`
	tmpMount  = `{"destination":"/tmp","type":{"tmpfs":{}}}`
)

func TestParseListVolumesFromMounts(t *testing.T) {
	cases := []struct {
		name   string
		mounts string
		want   []string
	}{
		{"none", ``, nil},
		{"one volume", vol("/data", "pgdata"), []string{"pgdata"}},
		{"mixed kinds keep only volumes in order", bindMount + "," + vol("/b", "b") + "," + tmpMount + "," + vol("/a", "a"), []string{"b", "a"}},
		{"only bind and tmpfs", bindMount + "," + tmpMount, nil},
		{"duplicates removed", vol("/x", "v") + "," + vol("/y", "v") + "," + vol("/z", "w"), []string{"v", "w"}},
	}
	for _, c := range cases {
		cs, err := ParseList([]byte("[" + entryWithMounts("c1", c.mounts) + "]"))
		if err != nil || len(cs) != 1 {
			t.Fatalf("%s: err=%v cs=%v", c.name, err, cs)
		}
		if !reflect.DeepEqual(cs[0].Volumes, c.want) {
			t.Errorf("%s: Volumes = %#v, want %#v", c.name, cs[0].Volumes, c.want)
		}
	}
}

func TestParseListWithoutMountsFieldKeepsOtherFields(t *testing.T) {
	in := `[{"status":{"state":"stopped","startedDate":"s"},"configuration":{"id":"x","labels":{"com.docker.compose.project":"p","com.docker.compose.service":"web"},"image":{"reference":"img:1"}}}]`
	cs, err := ParseList([]byte(in))
	if err != nil || len(cs) != 1 {
		t.Fatal(err)
	}
	c := cs[0]
	if c.ID != "x" || c.Name != "web" || c.State != "stopped" || c.Image != "img:1" || c.Project != "p" || c.Service != "web" || c.StartedAt != "s" || len(c.Volumes) != 0 {
		t.Errorf("container = %+v", c)
	}
}

func TestFormatJSONNormalizesEmptyContainers(t *testing.T) {
	cases := []struct{ name, in, want string }{
		{"empty array with blank lines", "[\n\n]", "[]"},
		{"empty object with spaces", "{  }", "{}"},
		{"empty inside object", `{"a":[ ],"b":{ },"c":1}`, "{\n  \"a\": [],\n  \"b\": {},\n  \"c\": 1\n}"},
		{"cli style array with one element", "[\n  {\n    \"id\": \"web\",\n    \"mounts\": [\n\n    ]\n  }\n]\n", "[\n  {\n    \"id\": \"web\",\n    \"mounts\": []\n  }\n]"},
	}
	for _, c := range cases {
		got, err := FormatJSON([]byte(c.in))
		if err != nil || got != c.want {
			t.Errorf("%s: got %q err=%v, want %q", c.name, got, err, c.want)
		}
	}
}

func TestFormatJSONKeepsKeyOrderValuesAndUnicode(t *testing.T) {
	in := `{"zeta":1,"alpha":{"y":true,"b":null,"m":[3,2,1]},"k":"ñ ✓ \u00e9 \"q\" <&>"}`
	want := "{\n  \"zeta\": 1,\n  \"alpha\": {\n    \"y\": true,\n    \"b\": null,\n    \"m\": [\n      3,\n      2,\n      1\n    ]\n  },\n  \"k\": \"ñ ✓ \\u00e9 \\\"q\\\" <&>\"\n}"
	got, err := FormatJSON([]byte(in))
	if err != nil || got != want {
		t.Errorf("got:\n%s\nerr=%v\nwant:\n%s", got, err, want)
	}
}

func TestFormatJSONRejectsInvalidInput(t *testing.T) {
	for _, in := range []string{"", "   ", "not json", `{"a":`, `[1,2`, `{"a":1}}`} {
		got, err := FormatJSON([]byte(in))
		if err == nil || got != "" {
			t.Errorf("%q: got %q err=%v, want an error and no text", in, got, err)
		}
	}
}

func TestFormatJSONIsIdempotent(t *testing.T) {
	in := "[\n\n{\"b\":[],\"a\":{\"x\":[1,{}]}}\n]"
	once, err := FormatJSON([]byte(in))
	if err != nil || once == "" {
		t.Fatalf("once: %q %v", once, err)
	}
	twice, err := FormatJSON([]byte(once))
	if err != nil || twice != once {
		t.Errorf("not idempotent:\n%s\n---\n%s", once, twice)
	}
}

func TestGetConfigRejectsUnsafeIDsWithoutRunningTheCLI(t *testing.T) {
	for _, id := range []string{"", "-a", "--all"} {
		out, err := GetConfig(id)
		if err == nil || out != "" {
			t.Errorf("GetConfig(%q) = %q, %v; want an error", id, out, err)
		}
	}
}

func entryWithNetworks(cfg, status string) string {
	s := `{"status":{"state":"running","startedDate":"s"`
	if status != "" {
		s += `,"networks":` + status
	}
	s += `},"configuration":{"id":"c1","labels":{},"image":{"reference":"img"}`
	if cfg != "" {
		s += `,"networks":` + cfg
	}
	return s + `}}`
}

func TestParseListNetworks(t *testing.T) {
	cases := []struct {
		name, cfg, status string
		want              []string
	}{
		{"none", ``, ``, nil},
		{"config objects", `[{"network":"default","options":{"hostname":"a"}}]`, ``, []string{"default"}},
		{"config strings", `["a","b"]`, ``, []string{"a", "b"}},
		{"status only", ``, `[{"network":"s1","ipv4Address":"10.0.0.2/24"}]`, []string{"s1"}},
		{"union config first", `[{"network":"b"}]`, `[{"network":"a"},{"network":"b"}]`, []string{"b", "a"}},
		{"duplicates removed", `[{"network":"x"},{"network":"x"}]`, `[{"network":"x"}]`, []string{"x"}},
		{"empty names ignored", `[{"network":""}]`, `[{"hostname":"h"}]`, nil},
	}
	for _, c := range cases {
		cs, err := ParseList([]byte("[" + entryWithNetworks(c.cfg, c.status) + "]"))
		if err != nil || len(cs) != 1 {
			t.Fatalf("%s: err=%v cs=%v", c.name, err, cs)
		}
		if !reflect.DeepEqual(cs[0].Networks, c.want) {
			t.Errorf("%s: Networks = %#v, want %#v", c.name, cs[0].Networks, c.want)
		}
	}
}

func TestParseListNetworksKeepOtherFields(t *testing.T) {
	in := `[` + entryWithNetworks(`[{"network":"n"}]`, `[{"network":"n"}]`) + `]`
	cs, err := ParseList([]byte(in))
	if err != nil || len(cs) != 1 {
		t.Fatal(err)
	}
	c := cs[0]
	if c.ID != "c1" || c.State != "running" || c.Image != "img" || c.StartedAt != "s" || len(c.Volumes) != 0 {
		t.Errorf("container = %+v", c)
	}
}
