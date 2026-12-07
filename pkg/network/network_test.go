package network

import (
	"go/ast"
	"go/parser"
	"go/token"
	"reflect"
	"testing"
)

const defaultNet = `{"configuration":{"creationDate":"2026-12-05T19:37:37Z","labels":{"com.apple.container.resource.role":"builtin"},"mode":"nat","name":"default","options":{},"plugin":"container-network-vmnet"},"id":"default","status":{"ipv4Gateway":"192.168.64.1","ipv4Subnet":"192.168.64.0/24","ipv6Subnet":"fd00:aaaa:bbbb:cccc::/64"}}`

func TestParseListFields(t *testing.T) {
	nets, err := ParseList([]byte("[" + defaultNet + "]"))
	if err != nil || len(nets) != 1 {
		t.Fatalf("err=%v nets=%v", err, nets)
	}
	want := Network{
		Name: "default", Mode: "nat", Plugin: "container-network-vmnet", Created: "2026-12-05T19:37:37Z",
		IPv4Subnet: "192.168.64.0/24", IPv4Gateway: "192.168.64.1", IPv6Subnet: "fd00:aaaa:bbbb:cccc::/64",
		Labels: map[string]string{"com.apple.container.resource.role": "builtin"},
	}
	got := nets[0]
	if len(got.Options) != 0 {
		t.Errorf("options = %v", got.Options)
	}
	got.Options = nil
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v\nwant %+v", got, want)
	}
}

func TestParseListKeepsOrderAndAcceptsEmpty(t *testing.T) {
	in := `[{"id":"b","configuration":{"name":"b"}},{"id":"a","configuration":{"name":"a"}},{"id":"c","configuration":{"name":"c"}}]`
	nets, err := ParseList([]byte(in))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, n := range nets {
		names = append(names, n.Name)
	}
	if !reflect.DeepEqual(names, []string{"b", "a", "c"}) {
		t.Errorf("names = %v", names)
	}
	for _, empty := range []string{"[]", " [ ] "} {
		nets, err := ParseList([]byte(empty))
		if err != nil || len(nets) != 0 {
			t.Errorf("%q: err=%v nets=%v", empty, err, nets)
		}
	}
}

func TestParseListInvalidJSON(t *testing.T) {
	for _, in := range []string{"", "not json", `{"a":1}`, `[{"id":`} {
		if nets, err := ParseList([]byte(in)); err == nil || nets != nil {
			t.Errorf("%q: err=%v nets=%v", in, err, nets)
		}
	}
}

func TestParseListToleratesMissingOptionalFields(t *testing.T) {
	nets, err := ParseList([]byte(`[{"id":"only-id"},{"configuration":{"name":"named"}}]`))
	if err != nil || len(nets) != 2 {
		t.Fatalf("err=%v nets=%v", err, nets)
	}
	if nets[0].Name != "only-id" || nets[1].Name != "named" {
		t.Errorf("names = %q %q", nets[0].Name, nets[1].Name)
	}
	for _, n := range nets {
		if n.Mode != "" || n.Plugin != "" || n.Created != "" || n.IPv4Subnet != "" || n.IPv4Gateway != "" || n.IPv6Subnet != "" || len(n.Labels) != 0 || len(n.Options) != 0 {
			t.Errorf("unexpected values: %+v", n)
		}
	}
}

func TestParseListOptionsWithNonStringValues(t *testing.T) {
	in := `[{"id":"x","configuration":{"name":"x","options":{"mtu":1280,"dns":true,"name":"s","list":[1,2],"none":null}}},` + defaultNet + `]`
	nets, err := ParseList([]byte(in))
	if err != nil || len(nets) != 2 {
		t.Fatalf("err=%v nets=%v", err, nets)
	}
	o := nets[0].Options
	for k, want := range map[string]string{"mtu": "1280", "dns": "true", "name": "s", "list": "[1 2]"} {
		if o[k] != want {
			t.Errorf("options[%s] = %q, want %q", k, o[k], want)
		}
	}
	if nets[1].Name != "default" {
		t.Error("the rest of the list must survive")
	}
}

func TestBuiltinLabelIsKept(t *testing.T) {
	nets, _ := ParseList([]byte("[" + defaultNet + "]"))
	if len(nets) != 1 || nets[0].Labels["com.apple.container.resource.role"] != "builtin" {
		t.Errorf("labels = %v", nets)
	}
}

func TestNoExportedMutatingFunctions(t *testing.T) {
	f, err := parser.ParseFile(token.NewFileSet(), "network.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var exported []string
	for _, d := range f.Decls {
		if fn, ok := d.(*ast.FuncDecl); ok && fn.Recv == nil && fn.Name.IsExported() {
			exported = append(exported, fn.Name.Name)
		}
	}
	if !reflect.DeepEqual(exported, []string{"ParseList", "ListAll"}) {
		t.Errorf("exported functions = %v: the package is read-only (no Create/Delete/Prune)", exported)
	}
}
