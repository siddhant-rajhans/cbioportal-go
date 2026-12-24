package clickhouse

import (
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

// TestInsertsAreNotDeduplicated checks that a process that turned insert
// deduplication off (ReplicaConsistentSettings) also says so with the setting
// ClickHouse 26.2 replaced insert_deduplicate with, only on a server that has
// it, asking each server once.
func TestInsertsAreNotDeduplicated(t *testing.T) {
	old := processSettings
	defer func() { processSettings = old }()
	for _, tt := range []struct{ known, want string }{{"1", "disable"}, {"0", ""}} {
		var got []string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			if strings.Contains(string(body), "system.settings") {
				got = append(got, "asked")
				w.Write([]byte(tt.known + "\n"))
				return
			}
			got = append(got, r.URL.Query().Get("deduplicate_insert"))
		}))
		insert := func(db string) {
			t.Helper()
			c := New(srv.URL, db)
			if _, err := c.Execute("INSERT INTO t VALUES (1)"); err != nil {
				t.Fatal(err)
			}
			if err := c.InsertStream("INSERT INTO t FORMAT TabSeparated", strings.NewReader("1\n")); err != nil {
				t.Fatal(err)
			}
		}
		processSettings = nil
		insert("api")
		processSettings = ReplicaConsistentSettings
		insert("raw")
		insert("ref")
		srv.Close()
		if want := []string{"", "", "asked", tt.want, tt.want, tt.want, tt.want}; !slices.Equal(got, want) {
			t.Errorf("deduplicate_insert known %s: requests %q, want %q", tt.known, got, want)
		}
	}
}
