package triggerkit

import (
	"reflect"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

func TestMapPrefersTheBoundAdapterThenTheDomain(t *testing.T) {
	reg := core.NewRegistry()
	mapper := func(name string, ok bool) Mapper {
		return func(req Request) ([]Native, bool) { return One(name, string(req.Via)+"/"+req.Adapter, nil), ok }
	}
	Register(reg, "acme", "", mapper("domain", true))
	Register(reg, "acme", "tracker-a", mapper("tracker-a", false))
	Register(reg, "acme", "vcs-b", mapper("vcs-b", true))
	bound := []Bound{{ViaTracker, "tracker-a"}, {ViaVCS, "vcs-b"}, {ViaVCS, ""}}
	got, ok := Map(reg, "acme", Request{Event: "acme.ping"}, bound...)
	if want := []Native{{Source: "vcs-b", Type: "vcs/vcs-b"}}; !ok || !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v ok=%v, want %+v", got, ok, want)
	}
	got, ok = Map(reg, "acme", Request{Event: "acme.ping"})
	if want := []Native{{Source: "domain", Type: "/"}}; !ok || !reflect.DeepEqual(got, want) {
		t.Fatalf("a domain mapper needs no binding: got %+v ok=%v", got, ok)
	}
	if _, ok := Map(reg, "other", Request{Event: "x"}, bound...); ok {
		t.Fatal("a kind of another domain must not reach acme's mappers")
	}
	if want := []string{"tracker-a", "vcs-b"}; !reflect.DeepEqual(MapperAdapters(reg), want) {
		t.Fatalf("MapperAdapters = %v, want %v", MapperAdapters(reg), want)
	}
}
