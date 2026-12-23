package sessionstore

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestMongoDataTypes(t *testing.T) {
	var data map[string]any
	if err := DecodeJSON([]byte(`{"small":7,"big":12345678901,"frac":1.5,"whole":2.0,"s":"x","b":true,"n":null,"arr":[1,"a"],"obj":{"k":-3}}`), &data); err != nil {
		t.Fatal(err)
	}
	d, err := mongoData(data)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]any{}
	for _, e := range d {
		got[e.Key] = e.Value
	}
	want := map[string]any{
		"small": int32(7), "big": int64(12345678901), "frac": 1.5, "whole": 2.0,
		"s": "x", "b": true, "n": nil,
		"arr": bson.A{int32(1), "a"},
		"obj": bson.D{{Key: "k", Value: int32(-3)}},
	}
	for k, v := range want {
		if !reflect.DeepEqual(got[k], v) {
			t.Errorf("%s: %#v (%T), want %#v (%T)", k, got[k], got[k], v, v)
		}
	}
	for i := 1; i < len(d); i++ {
		if d[i-1].Key > d[i].Key {
			t.Errorf("keys not sorted: %q before %q", d[i-1].Key, d[i].Key)
		}
	}
}

// TestMongoSessionRoundTrip converts data to BSON and back without changing
// its JSON, keeping whole doubles as doubles.
func TestMongoSessionRoundTrip(t *testing.T) {
	in := `{"arr":[1,"a",{"x":2.5}],"big":12345678901,"name":"Study ✓ <b>","n":null,"whole":2.0}`
	var data map[string]any
	if err := DecodeJSON([]byte(in), &data); err != nil {
		t.Fatal(err)
	}
	d, err := mongoData(data)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := bson.Marshal(bson.D{{Key: "_id", Value: bson.NewObjectID()}, {Key: "data", Value: d}, {Key: "source", Value: "p"}, {Key: "type", Value: "group"}})
	if err != nil {
		t.Fatal(err)
	}
	var m mongoSession
	if err := bson.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	s, err := m.session()
	if err != nil {
		t.Fatal(err)
	}
	out, _ := json.Marshal(s.Data)
	if string(out) != `{"arr":[1,"a",{"x":2.5}],"big":12345678901,"n":null,"name":"Study ✓ \u003cb\u003e","whole":2.0}` {
		t.Errorf("round trip: %s", out)
	}
	again, _ := mongoData(s.Data)
	if !reflect.DeepEqual(again, d) {
		t.Errorf("second conversion differs:\n%#v\n%#v", again, d)
	}
	if len(s.ID) != 24 || s.Source != "p" || s.Type != "group" {
		t.Errorf("session: %+v", s)
	}
}

func TestMongoID(t *testing.T) {
	if _, ok := mongoID("5f9b3c2a1d4e5f6a7b8c9d0e").(bson.ObjectID); !ok {
		t.Error("hex id is not an ObjectId")
	}
	if v, ok := mongoID("my-study").(string); !ok || v != "my-study" {
		t.Error("custom id is not kept as a string")
	}
}

func TestNewMongoStoreSettings(t *testing.T) {
	st, err := NewMongoStore("mongodb://127.0.0.1:1/sessions_db", "", "p")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if st.Database() != "sessions_db" {
		t.Errorf("database from URI: %s", st.Database())
	}
	st2, err := NewMongoStore("mongodb://127.0.0.1:1", "", "p")
	if err != nil {
		t.Fatal(err)
	}
	defer st2.Close()
	if st2.Database() != DefaultMongoDatabase {
		t.Errorf("default database: %s", st2.Database())
	}
	if _, err := NewMongoStore("http://x", "", "p"); err == nil {
		t.Error("http URI accepted")
	}
	_, err = NewMongoStore("mongodb://u:hunter2@host:notaport/db", "", "p")
	if err == nil || strings.Contains(err.Error(), "hunter2") {
		t.Errorf("bad URI error leaks or is missing: %v", err)
	}
}

// mongoTestStore connects to SESSION_MONGO_TEST_URI (e.g. a throwaway
// `docker run -p 127.0.0.1:27117:27017 mongo:8.0`) with a fresh database.
func mongoTestStore(t *testing.T, source string) *MongoStore {
	t.Helper()
	uri := os.Getenv("SESSION_MONGO_TEST_URI")
	if uri == "" {
		t.Skip("SESSION_MONGO_TEST_URI not set")
	}
	db := os.Getenv("SESSION_MONGO_TEST_DB")
	if db == "" {
		db = fmt.Sprintf("sessiontest_%d", time.Now().UnixNano())
		t.Cleanup(func() {
			st, err := NewMongoStore(uri, db, source)
			if err == nil {
				ctx, cancel := mongoCtx()
				st.db.Drop(ctx)
				cancel()
				st.Close()
			}
		})
	}
	st, err := NewMongoStore(uri, db, source)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

func jsonMap(t *testing.T, s string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := DecodeJSON([]byte(s), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestMongoStore(t *testing.T) {
	st := mongoTestStore(t, "public_portal")

	id, err := st.Create("virtual_study", jsonMap(t, `{"name":"A","users":["Alice@x.org"],"studies":[{"id":"s1","samples":["a","b"]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	again, err := st.Create("virtual_study", jsonMap(t, `{"studies":[{"samples":["a","b"],"id":"s1"}],"users":["Alice@x.org"],"name":"A"}`))
	if err != nil || again != id {
		t.Errorf("identical data: %s %v, want %s", again, err, id)
	}
	other, err := st.Create("group", jsonMap(t, `{"name":"A","users":["Alice@x.org"],"studies":[{"id":"s1","samples":["a","b"]}]}`))
	if err != nil || other == id {
		t.Errorf("same data, other type: %s %v", other, err)
	}
	s, err := st.Get("virtual_study", id)
	if err != nil || s.Data["name"] != "A" || s.Source != "public_portal" || s.Type != "virtual_study" || s.Checksum == "" {
		t.Fatalf("get: %+v %v", s, err)
	}
	if _, err := st.Get("group", id); !errors.Is(err, ErrNotFound) {
		t.Errorf("get from other type: %v", err)
	}
	if _, err := st.Get("virtual_study", "000000000000000000000000"); !errors.Is(err, ErrNotFound) {
		t.Errorf("get missing: %v", err)
	}

	if err := st.Insert("virtual_study", "my_vs", jsonMap(t, `{"name":"custom","owner":"Bob"}`)); err != nil {
		t.Fatal(err)
	}
	if err := st.Insert("virtual_study", "my_vs", jsonMap(t, `{"name":"other"}`)); !errors.Is(err, ErrConflict) {
		t.Errorf("taken id: %v", err)
	}
	if err := st.Insert("virtual_study", "my_vs2", jsonMap(t, `{"name":"custom","owner":"Bob"}`)); !errors.Is(err, ErrConflict) {
		t.Errorf("identical data under a new id: %v", err)
	}
	if s, err := st.Get("virtual_study", "my_vs"); err != nil || s.ID != "my_vs" {
		t.Errorf("get custom id: %+v %v", s, err)
	}

	if err := st.Update("virtual_study", id, jsonMap(t, `{"name":"A2","users":["alice@x.org","carol"]}`)); err != nil {
		t.Fatal(err)
	}
	if s, _ := st.Get("virtual_study", id); s == nil || s.Data["name"] != "A2" || s.Checksum != Checksum(s.Data) {
		t.Errorf("after update: %+v", s)
	}
	if err := st.Update("virtual_study", "nope", jsonMap(t, `{}`)); !errors.Is(err, ErrNotFound) {
		t.Errorf("update missing: %v", err)
	}

	list, err := st.Find("virtual_study", Filter{Users: "ALICE@X.ORG"})
	if err != nil || len(list) != 1 || list[0].ID != id {
		t.Errorf("find users: %+v %v", list, err)
	}
	list, _ = st.Find("virtual_study", Filter{Owner: "bob"})
	if len(list) != 1 || list[0].ID != "my_vs" {
		t.Errorf("find owner: %+v", list)
	}
	if _, err := st.Create("settings", jsonMap(t, `{"owner":"bob","origin":["s1","s2"],"page":"study_view"}`)); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		origin []string
		want   int
	}{{[]string{"s2", "s1"}, 1}, {[]string{"s1"}, 0}, {[]string{"s1", "s2", "s3"}, 0}} {
		list, err := st.Find("settings", Filter{Owner: "bob", Origin: c.origin, HasOrigin: true, Page: "study_view"})
		if err != nil || len(list) != c.want {
			t.Errorf("find origin %v: %d %v, want %d", c.origin, len(list), err, c.want)
		}
	}
	if list, _ := st.Find("settings", Filter{Owner: "bob", Page: "results_view"}); len(list) != 0 {
		t.Errorf("find page: %+v", list)
	}

	// Another portal instance's sessions in the same database stay apart.
	genie := &MongoStore{client: st.client, db: st.db, Source: "genie_portal"}
	if _, err := genie.Get("virtual_study", id); !errors.Is(err, ErrNotFound) {
		t.Errorf("other source get: %v", err)
	}
	if list, _ := genie.Find("virtual_study", Filter{Users: "alice@x.org"}); len(list) != 0 {
		t.Errorf("other source find: %+v", list)
	}
	if gid, err := genie.Create("virtual_study", jsonMap(t, `{"name":"A2","users":["alice@x.org","carol"]}`)); err != nil || gid == id {
		t.Errorf("other source create: %s %v", gid, err)
	}

	if err := st.Remove("virtual_study", id); err != nil {
		t.Fatal(err)
	}
	if err := st.Remove("virtual_study", id); !errors.Is(err, ErrNotFound) {
		t.Errorf("remove twice: %v", err)
	}
}

// TestMongoStoreSessionServiceCompat checks documents both ways against a
// session service using the same database: SESSION_SERVICE_TEST_URL is its
// instance URL (…/api/sessions/{source}/), SESSION_SERVICE_TEST_USER and
// _PASSWORD its basic auth, SESSION_MONGO_TEST_DB the database it uses.
func TestMongoStoreSessionServiceCompat(t *testing.T) {
	base := strings.TrimRight(os.Getenv("SESSION_SERVICE_TEST_URL"), "/")
	if base == "" || os.Getenv("SESSION_MONGO_TEST_DB") == "" {
		t.Skip("SESSION_SERVICE_TEST_URL or SESSION_MONGO_TEST_DB not set")
	}
	source := base[strings.LastIndex(base, "/")+1:]
	st := mongoTestStore(t, source)
	call := func(method, path, body string) (int, []byte) {
		t.Helper()
		var rd io.Reader
		if body != "" {
			rd = strings.NewReader(body)
		}
		req, _ := http.NewRequest(method, base+path, rd)
		req.Header.Set("Content-Type", "application/json")
		if u := os.Getenv("SESSION_SERVICE_TEST_USER"); u != "" {
			req.SetBasicAuth(u, os.Getenv("SESSION_SERVICE_TEST_PASSWORD"))
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, raw
	}
	stamp := time.Now().UnixNano()

	// Saved by the service, read, found, updated and removed by the store.
	body := fmt.Sprintf(`{"name":"svc %d","users":["Svc@x.org"],"created":1734970000000,"ratio":0.25,"whole":3.0,"studies":[{"id":"acc_tcga","samples":["s1"]}]}`, stamp)
	code, raw := call(http.MethodPost, "/virtual_study", body)
	if code != 200 {
		t.Fatalf("service create: %d %s", code, raw)
	}
	var created struct{ ID string }
	json.Unmarshal(raw, &created)
	s, err := st.Get("virtual_study", created.ID)
	if err != nil {
		t.Fatalf("store get of service session %s: %v", created.ID, err)
	}
	_, svcRaw := call(http.MethodGet, "/virtual_study/"+created.ID, "")
	svc, err := decodeSession(svcRaw)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(jsonNorm(t, s.Data), jsonNorm(t, svc.Data)) || s.Source != svc.Source || s.Type != svc.Type {
		t.Errorf("store and service disagree:\nstore   %s\nservice %s", jsonText(s.Data), jsonText(svc.Data))
	}
	if list, err := st.Find("virtual_study", Filter{Users: "svc@X.org"}); err != nil || !hasID(list, created.ID) {
		t.Errorf("store find of service session: %v", err)
	}
	if again, err := st.Create("virtual_study", s.Data); err != nil || again == "" {
		t.Errorf("store create of identical data: %s %v", again, err)
	}
	s.Data["name"] = fmt.Sprintf("svc %d updated", stamp)
	if err := st.Update("virtual_study", created.ID, s.Data); err != nil {
		t.Fatal(err)
	}
	_, svcRaw = call(http.MethodGet, "/virtual_study/"+created.ID, "")
	if svc, err := decodeSession(svcRaw); err != nil || svc.Data["name"] != s.Data["name"] || !bytes.Contains(svcRaw, []byte(`"whole":3.0`)) {
		t.Errorf("service read after store update: %s", svcRaw)
	}

	// Saved by the store, read, queried, updated and removed by the service.
	id, err := st.Create("group", jsonMap(t, fmt.Sprintf(`{"name":"go %d","users":["Go@x.org"],"studies":[{"id":"acc_tcga","samples":["s1","s2"]}],"origin":["acc_tcga"]}`, stamp)))
	if err != nil {
		t.Fatal(err)
	}
	code, svcRaw = call(http.MethodGet, "/group/"+id, "")
	svc, err = decodeSession(svcRaw)
	if code != 200 || err != nil || svc.Data["name"] != fmt.Sprintf("go %d", stamp) {
		t.Fatalf("service get of store session: %d %s", code, svcRaw)
	}
	q, _ := json.Marshal(Filter{Users: "go@X.ORG"}.MongoQuery())
	code, svcRaw = call(http.MethodPost, "/group/query/fetch", string(q))
	if code != 200 || !bytes.Contains(svcRaw, []byte(id)) {
		t.Errorf("service query of store session: %d %s", code, svcRaw)
	}
	code, svcRaw = call(http.MethodPut, "/group/"+id, fmt.Sprintf(`{"name":"go %d by service","users":["Go@x.org"]}`, stamp))
	if code != 200 {
		t.Fatalf("service update of store session: %d %s", code, svcRaw)
	}
	if s, err := st.Get("group", id); err != nil || s.Data["name"] != fmt.Sprintf("go %d by service", stamp) {
		t.Errorf("store read after service update: %+v %v", s, err)
	}
	if err := st.Insert("virtual_study", fmt.Sprintf("custom_%d", stamp), jsonMap(t, fmt.Sprintf(`{"name":"custom %d"}`, stamp))); err != nil {
		t.Fatal(err)
	}
	if code, raw := call(http.MethodGet, fmt.Sprintf("/virtual_study/custom_%d", stamp), ""); code != 200 {
		t.Errorf("service get of custom id: %d %s", code, raw)
	}
	if code, raw := call(http.MethodDelete, "/group/"+id, ""); code != 200 {
		t.Errorf("service delete of store session: %d %s", code, raw)
	}
	if _, err := st.Get("group", id); !errors.Is(err, ErrNotFound) {
		t.Errorf("store get after service delete: %v", err)
	}
}

func jsonText(v any) string { raw, _ := json.Marshal(v); return string(raw) }

func jsonNorm(t *testing.T, v any) any {
	var out any
	if err := json.Unmarshal([]byte(jsonText(v)), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func hasID(list []*Session, id string) bool {
	for _, s := range list {
		if s.ID == id {
			return true
		}
	}
	return false
}
