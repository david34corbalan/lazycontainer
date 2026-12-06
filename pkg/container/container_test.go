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
