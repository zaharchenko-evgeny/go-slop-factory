package triggerkit

import (
	"reflect"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

func TestRegisterAndLookupMapper(t *testing.T) {
	reg := core.NewRegistry()
	Register(reg, "queue", "host", func(req Request) ([]Native, bool) {
		return One("host", req.Event, Pick(req.Filters, "a", "empty")), req.Via == ViaTracker
	})
	fn, ok := Lookup(reg, "queue", "host")
	if !ok {
		t.Fatal("mapper not found")
	}
	got, ok := fn(Request{Event: "e", Via: ViaTracker, Filters: map[string]string{"a": "1", "b": "2", "empty": ""}})
	if want := []Native{{Source: "host", Type: "e", Filters: map[string]string{"a": "1"}}}; !ok || !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v ok=%v, want %+v", got, ok, want)
	}
	if got, _ := fn(Request{Event: "e"}); got[0].Filters != nil {
		t.Fatalf("empty filters must be nil, got %v", got[0].Filters)
	}
	for _, miss := range [][2]string{{"queue", "other"}, {"other", "host"}, {"queue", ""}} {
		if _, ok := Lookup(reg, miss[0], miss[1]); ok {
			t.Fatalf("mapper found for %v", miss)
		}
	}
}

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
