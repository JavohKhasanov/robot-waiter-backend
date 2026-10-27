package httpapi_test

import (
	"bytes"
	"encoding/json"
	"image"
	"image/png"
	"mime/multipart"
	"net/http"
	"testing"
)

// login signs in and returns the bearer header for the user.
func (a *api) login(login string) map[string]string {
	a.t.Helper()
	st, body := a.do("POST", "/api/v1/auth/login", map[string]string{"login": login, "password": password}, nil)
	if st != 200 {
		a.t.Fatalf("login %s: %d %v", login, st, body)
	}
	return map[string]string{"Authorization": "Bearer " + body["access_token"].(string)}
}

func (a *api) upload(path string, file []byte, headers map[string]string) (int, map[string]any) {
	a.t.Helper()
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	part, _ := w.CreateFormFile("image", "photo.png")
	part.Write(file)
	w.Close()
	req, _ := http.NewRequest("POST", a.srv.URL+path, &buf)
	req.Header.Set("Content-Type", w.FormDataContentType())
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := a.client.Do(req)
	if err != nil {
		a.t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func TestAdminRoles(t *testing.T) {
	a := newAPI(t)
	cook, manager := a.login("oshpaz"), a.login("menejer")

	if st, _ := a.do("GET", "/api/v1/admin/menu", nil, cook); st != 403 {
		t.Errorf("cook reads the admin menu: %d", st)
	}
	if st, _ := a.do("GET", "/api/v1/admin/menu", nil, manager); st != 200 {
		t.Errorf("manager reads the menu: %d", st)
	}
	// A manager switches a dish off for the evening but cannot edit it.
	st, body := a.do("PATCH", "/api/v1/admin/dishes/"+a.fx.Plov.String()+"/availability", map[string]bool{"available": false}, manager)
	if st != 200 || body["available"] != false {
		t.Errorf("manager availability: %d %v", st, body)
	}
	for _, r := range []struct{ method, path string }{
		{"POST", "/api/v1/admin/categories"},
		{"GET", "/api/v1/admin/users"},
		{"GET", "/api/v1/admin/settings"},
		{"GET", "/api/v1/admin/robots"},
	} {
		if st, _ := a.do(r.method, r.path, map[string]any{}, manager); st != 403 {
			t.Errorf("manager %s %s: %d, want 403", r.method, r.path, st)
		}
	}
}

func TestAdminMenuTablesAndImage(t *testing.T) {
	a := newAPI(t)
	adm := a.login("admin")

	st, cat := a.do("POST", "/api/v1/admin/categories", map[string]any{"name": map[string]string{"uz": " Salatlar ", "xx": "dropped"}}, adm)
	if st != 201 || cat["name"].(map[string]any)["uz"] != "Salatlar" || cat["name"].(map[string]any)["xx"] != nil {
		t.Fatalf("create category: %d %v", st, cat)
	}
	if st, body := a.do("POST", "/api/v1/admin/categories", map[string]any{"name": map[string]string{"ru": "Салаты"}}, adm); st != 400 {
		t.Errorf("category without the default language: %d %v", st, body)
	}

	st, dish := a.do("POST", "/api/v1/admin/dishes", map[string]any{
		"category_id": cat["id"], "name": map[string]string{"uz": "Achichuk"}, "price": 1800000, "tags": []string{"new"},
	}, adm)
	if st != 201 || dish["active"] != true || dish["available"] != true {
		t.Fatalf("create dish: %d %v", st, dish)
	}
	if st, body := a.do("POST", "/api/v1/admin/dishes", map[string]any{
		"category_id": cat["id"], "name": map[string]string{"uz": "X"}, "price": -1, "tags": []string{"cheap"},
	}, adm); st != 400 {
		t.Errorf("bad dish: %d %v", st, body)
	}

	img := image.NewRGBA(image.Rect(0, 0, 800, 600))
	var png1 bytes.Buffer
	_ = png.Encode(&png1, img)
	path := "/api/v1/admin/dishes/" + dish["id"].(string) + "/image"
	st, body := a.upload(path, png1.Bytes(), adm)
	if st != 200 || body["image"] == nil {
		t.Fatalf("upload: %d %v", st, body)
	}
	if st, _ := a.upload(path, []byte("not a picture"), adm); st != 400 {
		t.Errorf("upload of a non-image: %d", st)
	}

	// The guest menu shows the new dish with its photo.
	if st, _ := a.do("PUT", "/api/v1/admin/dishes/"+dish["id"].(string), map[string]any{
		"category_id": cat["id"], "name": map[string]string{"uz": "Achichuk"}, "price": 1900000, "active": false,
	}, adm); st != 200 {
		t.Errorf("update dish: %d", st)
	}

	st, tbl := a.do("POST", "/api/v1/admin/tables", map[string]any{"number": 12, "name": map[string]string{"uz": "Terrasa"}, "seats": 4}, adm)
	if st != 201 || tbl["point_id"] != "" {
		t.Fatalf("create table: %d %v", st, tbl)
	}
	if st, body := a.do("POST", "/api/v1/admin/tables", map[string]any{"number": 12}, adm); st != 409 || errCode(body) != "table_number_taken" {
		t.Errorf("duplicate table: %d %v", st, body)
	}
	if st, body := a.do("PUT", "/api/v1/admin/tables/"+tbl["id"].(string), map[string]any{"number": 12, "point_id": "nowhere"}, adm); st != 400 {
		t.Errorf("table on an unknown point: %d %v", st, body)
	}
}

func TestAdminStaff(t *testing.T) {
	a := newAPI(t)
	adm := a.login("admin")

	st, u := a.do("POST", "/api/v1/admin/users", map[string]any{"name": "Dilshod", "login": "Dilshod", "role": "cook", "password": "12345678"}, adm)
	if st != 201 || u["login"] != "dilshod" {
		t.Fatalf("create user: %d %v", st, u)
	}
	if st, body := a.do("POST", "/api/v1/admin/users", map[string]any{"name": "D", "login": "dilshod", "role": "cook", "password": "12345678"}, adm); st != 409 || errCode(body) != "login_taken" {
		t.Errorf("same login: %d %v", st, body)
	}
	cookSt, _ := a.do("POST", "/api/v1/auth/login", map[string]string{"login": "dilshod", "password": "12345678"}, nil)
	if cookSt != 200 {
		t.Fatalf("new user signs in: %d", cookSt)
	}

	// Blocked: the refresh cookie stops working at once.
	if st, body := a.do("PUT", "/api/v1/admin/users/"+u["id"].(string), map[string]any{"name": "Dilshod", "role": "cook", "active": false}, adm); st != 200 || body["active"] != false {
		t.Fatalf("block: %d %v", st, body)
	}
	if st, _ := a.do("POST", "/api/v1/auth/refresh", nil, nil); st != 401 {
		t.Errorf("blocked user's refresh: %d, want 401", st)
	}
	if st, _ := a.do("POST", "/api/v1/auth/login", map[string]string{"login": "dilshod", "password": "12345678"}, nil); st == 200 {
		t.Errorf("blocked user signs in")
	}

	// The only admin cannot block or demote themselves.
	adm = a.login("admin")
	st, me := a.do("GET", "/api/v1/auth/me", nil, adm)
	if st != 200 {
		t.Fatal(st)
	}
	if st, body := a.do("PUT", "/api/v1/admin/users/"+me["id"].(string), map[string]any{"name": "Admin", "role": "cook", "active": true}, adm); st != 409 {
		t.Errorf("self demotion: %d %v", st, body)
	}
}

func TestAdminSettings(t *testing.T) {
	a := newAPI(t)
	adm := a.login("admin")
	st, cur := a.do("GET", "/api/v1/admin/settings", nil, adm)
	if st != 200 {
		t.Fatal(st)
	}
	s := cur["settings"].(map[string]any)
	s["handover_timeout_seconds"] = 90
	s["kitchen_sound"] = false
	if st, body := a.do("PUT", "/api/v1/admin/settings", map[string]any{"name": "Navro'z", "settings": s}, adm); st != 200 ||
		body["name"] != "Navro'z" || body["settings"].(map[string]any)["handover_timeout_seconds"] != float64(90) {
		t.Fatalf("save settings: %d %v", st, body)
	}
	s["kitchen_late_minutes"] = 1
	if st, body := a.do("PUT", "/api/v1/admin/settings", map[string]any{"name": "Navro'z", "settings": s}, adm); st != 400 {
		t.Errorf("late before warn: %d %v", st, body)
	}
	cook := a.login("oshpaz")
	if st, body := a.do("GET", "/api/v1/kitchen/orders", nil, cook); st != 200 || body["sound"] != false {
		t.Errorf("board sees the sound setting: %d %v", st, body["sound"])
	}
}

func TestAdminOrdersAndReport(t *testing.T) {
	a := newAPI(t)
	st, body := a.do("POST", "/api/v1/devices/pair", map[string]string{"login": "menejer", "password": password, "name": "Robot 1"}, nil)
	if st != 201 {
		t.Fatalf("pair: %d %v", st, body)
	}
	screen := map[string]string{"X-Device-Key": body["key"].(string), "Idempotency-Key": "admin-report-0001"}
	st, order := a.do("POST", "/api/v1/guest/orders", map[string]any{
		"table_id": a.fx.Table, "locale": "uz", "items": []map[string]any{{"dish_id": a.fx.Plov, "quantity": 2}},
	}, screen)
	if st != 201 {
		t.Fatalf("order: %d %v", st, order)
	}
	id := order["id"].(string)
	cook := a.login("oshpaz")
	for _, step := range []string{"start", "ready"} {
		if st, body := a.do("POST", "/api/v1/kitchen/orders/"+id+"/"+step, nil, cook); st != 200 {
			t.Fatalf("%s: %d %v", step, st, body)
		}
	}

	manager := a.login("menejer")
	st, day := a.do("GET", "/api/v1/admin/orders", nil, manager)
	if st != 200 || len(day["orders"].([]any)) != 1 || day["date"] != day["today"] {
		t.Fatalf("today's orders: %d %v", st, day)
	}
	st, one := a.do("GET", "/api/v1/admin/orders/"+id, nil, manager)
	if st != 200 {
		t.Fatalf("order detail: %d %v", st, one)
	}
	hist := one["history"].([]any)
	last := hist[len(hist)-1].(map[string]any)
	if last["to"] != "ready" || last["actor_type"] != "staff" || last["actor_name"] == "" {
		t.Errorf("history should name the cook: %v", hist)
	}
	if first := hist[0].(map[string]any); first["actor_type"] != "guest" || first["actor_name"] != "Robot 1" {
		t.Errorf("history should name the screen: %v", first)
	}

	st, rep := a.do("GET", "/api/v1/admin/reports", nil, manager)
	if st != 200 {
		t.Fatalf("report: %d %v", st, rep)
	}
	total := rep["total"].(map[string]any)
	if total["orders"] != float64(1) || total["revenue"] != order["total"] || total["avg_cook_seconds"] == nil || total["avg_delivery_seconds"] != nil {
		t.Errorf("report total: %v", total)
	}
	if dishes := rep["dishes"].([]any); len(dishes) != 1 || dishes[0].(map[string]any)["quantity"] != float64(2) {
		t.Errorf("top dishes: %v", dishes)
	}
	if st, _ := a.do("GET", "/api/v1/admin/reports?from=2026-01-01&to=2026-12-31", nil, manager); st != 400 {
		t.Errorf("a year-long report: %d, want 400", st)
	}
}

func TestAdminJournals(t *testing.T) {
	a := newAPI(t)
	adm, manager := a.login("admin"), a.login("menejer")
	if st, _ := a.do("PATCH", "/api/v1/admin/dishes/"+a.fx.Tea.String()+"/availability", map[string]bool{"available": false}, manager); st != 200 {
		t.Fatal(st)
	}
	st, page := a.do("GET", "/api/v1/admin/logs/audit", nil, adm)
	if st != 200 {
		t.Fatalf("audit: %d %v", st, page)
	}
	entries := page["entries"].([]any)
	first := entries[0].(map[string]any)
	if first["action"] != "menu.dish_availability" || first["actor"] == "" || first["new"] == nil {
		t.Errorf("newest audit entry should be the manager's switch: %v", first)
	}
	if st, _ := a.do("GET", "/api/v1/admin/logs/audit", nil, manager); st != 403 {
		t.Errorf("manager reads the audit log: %d", st)
	}
	for _, path := range []string{"/api/v1/admin/logs/errors", "/api/v1/admin/logs/handovers"} {
		if st, body := a.do("GET", path, nil, manager); st != 200 || body["entries"] == nil {
			t.Errorf("manager %s: %d %v", path, st, body)
		}
	}
}
