package httpapi_test

import (
	"testing"
)

// TestTableQRCode: every table gets a code the admin can print and renew;
// the page behind it needs no sign-in and refuses unknown codes.
func TestTableQRCode(t *testing.T) {
	a := newAPI(t)
	admin := a.login("admin")
	token := func() string {
		t.Helper()
		_, body := a.do("GET", "/api/v1/admin/tables", nil, admin)
		for _, x := range body["tables"].([]any) {
			if x := x.(map[string]any); x["id"] == a.fx.Table.String() {
				return x["call_token"].(string)
			}
		}
		t.Fatal("table missing")
		return ""
	}
	code := token()
	if len(code) < 20 || token() != code {
		t.Fatalf("a stable code per table: %q", code)
	}

	st, page := a.do("GET", "/api/v1/public/calls/"+code, nil, nil)
	if st != 200 || page["table"].(map[string]any)["number"].(float64) != 7 || page["call"] != nil || page["restaurant"] != "Test" {
		t.Fatalf("the page: %d %v", st, page)
	}
	if st, body := a.do("GET", "/api/v1/public/calls/not-a-code", nil, nil); st != 404 || errCode(body) != "unknown_code" {
		t.Fatalf("unknown code: %d %v", st, body)
	}
	// The fixture's table is on no robot's map yet.
	if st, body := a.do("POST", "/api/v1/public/calls/"+code, nil, nil); st != 409 || errCode(body) != "table_has_no_point" {
		t.Fatalf("call to a table no robot can reach: %d %v", st, body)
	}

	st, renewed := a.do("POST", "/api/v1/admin/tables/"+a.fx.Table.String()+"/call-token", nil, admin)
	if st != 200 || renewed["call_token"] == code {
		t.Fatalf("renew: %d %v", st, renewed)
	}
	if st, _ := a.do("GET", "/api/v1/public/calls/"+code, nil, nil); st != 404 {
		t.Fatalf("the old printed code still works: %d", st)
	}
	if st, _ := a.do("POST", "/api/v1/admin/tables/"+a.fx.Table.String()+"/call-token", nil, a.login("menejer")); st != 403 {
		t.Fatalf("a manager renews codes: %d", st)
	}

	cook := a.login("oshpaz")
	if st, body := a.do("GET", "/api/v1/kitchen/calls", nil, cook); st != 200 || len(body["calls"].([]any)) != 0 {
		t.Fatalf("kitchen's calls: %d %v", st, body)
	}
}
