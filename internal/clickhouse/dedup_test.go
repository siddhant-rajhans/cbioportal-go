package clickhouse

import (
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

// TestInsertsAreNotDeduplicated checks the requests of a process with
// ReplicaConsistentSettings, which turn insert deduplication off. ClickHouse
// 26.2 replaced their insert_deduplicate with deduplicate_insert, so a server
// that has the new setting gets it too. Each server is asked once, and again
// if its answer is neither 0 nor 1.
func TestInsertsAreNotDeduplicated(t *testing.T) {
	old := processSettings
	defer func() { processSettings = old }()
	for _, tt := range []struct{ answers, want []string }{
		{[]string{"1"}, []string{"", "", "asked", "disable", "disable", "disable", "disable"}},
		{[]string{"0"}, []string{"", "", "asked", "", "", "", ""}},
		{[]string{"", "1"}, []string{"", "", "asked", "asked", "disable", "disable", "disable", "disable"}},
	} {
		deduplicateInsertKnown.Clear()
		answers := tt.answers
		var got []string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			if strings.Contains(string(body), "system.settings") {
				got = append(got, "asked")
				w.Write([]byte(answers[0] + "\n"))
				answers = answers[1:]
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
		if !slices.Equal(got, tt.want) {
			t.Errorf("answers %q: deduplicate_insert in the requests is %q, want %q", tt.answers, got, tt.want)
		}
	}
}
