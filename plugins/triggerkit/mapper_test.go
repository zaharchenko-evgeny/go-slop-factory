package triggerkit

import (
	"reflect"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

func TestRegisterAndLookupMapper(t *testing.T) {
	reg := core.NewRegistry()
	Register(reg, "host", func(req Request) ([]Native, bool) {
		return One("host", req.Event, Pick(req.Filters, "a", "empty")), req.Via == ViaTracker
	})
	fn, ok := Lookup(reg, "host")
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
	if _, ok := Lookup(reg, "other"); ok {
		t.Fatal("unregistered adapter found")
	}
}
