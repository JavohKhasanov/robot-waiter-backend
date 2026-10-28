package httpapi_test

import (
	"testing"
)

// TestHallFollowsOrders: a table turns from free to ordered to ready as
// its order moves through the kitchen, on the hall view and on the
// screens' table picker alike.
func TestHallFollowsOrders(t *testing.T) {
	a := newAPI(t)
	st, body := a.do("POST", "/api/v1/devices/pair", map[string]string{"login": "menejer", "password": password, "name": "Robot 1"}, nil)
	if st != 201 {
		t.Fatalf("pair: %d %v", st, body)
	}
	key := body["key"].(string)
	cook := a.login("oshpaz")

	table := func(path string, headers map[string]string) map[string]any {
		t.Helper()
		st, body := a.do("GET", path, nil, headers)
		if st != 200 {
			t.Fatalf("%s: %d %v", path, st, body)
		}
		for _, x := range body["tables"].([]any) {
			if x := x.(map[string]any); x["id"] == a.fx.Table.String() {
				return x
			}
		}
		t.Fatalf("%s: table missing", path)
		return nil
	}
	hall := func() map[string]any { return table("/api/v1/kitchen/hall", cook) }

	if got := hall(); got["status"] != "free" || got["since"] != nil || len(got["orders"].([]any)) != 0 {
		t.Fatalf("before any order: %v", got)
	}
	order := func(idem string) string {
		st, o := a.do("POST", "/api/v1/guest/orders", map[string]any{
			"table_id": a.fx.Table, "locale": "uz", "items": []map[string]any{{"dish_id": a.fx.Plov, "quantity": 1}},
		}, map[string]string{"X-Device-Key": key, "Idempotency-Key": idem})
		if st != 201 {
			t.Fatalf("order: %d %v", st, o)
		}
		return o["id"].(string)
	}
	id := order("hall-test-0001")
	if got := hall(); got["status"] != "ordered" || got["since"] == nil || len(got["orders"].([]any)) != 1 {
		t.Fatalf("after ordering: %v", got)
	}
	for _, step := range []string{"start", "ready"} {
		if st, body := a.do("POST", "/api/v1/kitchen/orders/"+id+"/"+step, nil, cook); st != 200 {
			t.Fatalf("%s: %d %v", step, st, body)
		}
	}
	if got := hall(); got["status"] != "ready" {
		t.Fatalf("after ready: %v", got)
	}

	// A second order still cooking: the ready one is the more urgent.
	order("hall-test-0002")
	if got := hall(); got["status"] != "ready" || len(got["orders"].([]any)) != 2 {
		t.Fatalf("ready and cooking: %v", got)
	}
	if got := table("/api/v1/guest/tables", map[string]string{"X-Device-Key": key}); got["status"] != "ready" {
		t.Fatalf("the table picker: %v", got)
	}
}
