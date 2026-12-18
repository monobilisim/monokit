package uninstall

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/monobilisim/monokit/common"
)

// fakeRedmine serves /projects/<id>.json from a map of identifier => status and
// records the identifiers that were requested.
type fakeRedmine struct {
	mu        sync.Mutex
	projects  map[string]int
	requested []string
}

func (f *fakeRedmine) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/projects/"), ".json")
	f.mu.Lock()
	f.requested = append(f.requested, id)
	status, ok := f.projects[id]
	f.mu.Unlock()
	if !ok {
		http.NotFound(w, r)
		return
	}
	fmt.Fprintf(w, `{"project":{"id":1,"identifier":%q,"status":%d}}`, id, status)
}

func (f *fakeRedmine) take() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	r := f.requested
	f.requested = nil
	return r
}

func setup(t *testing.T, projects map[string]int) *fakeRedmine {
	t.Helper()
	fake := &fakeRedmine{projects: projects}
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)

	oldConfig, oldCache := common.Config, projectCacheFile
	t.Cleanup(func() { common.Config, projectCacheFile = oldConfig, oldCache })

	common.Config.Identifier = "acme-web-db1"
	common.Config.Redmine.Url = srv.URL
	common.Config.Redmine.Project_id = ""
	common.Config.Alarm.Webhook_urls = nil
	projectCacheFile = filepath.Join(t.TempDir(), "uninstall_project")
	ProjectIdentifier = ""
	return fake
}

func equal(a, b []string) bool {
	return strings.Join(a, ",") == strings.Join(b, ",")
}

func TestCachedProjectIsTriedFirst(t *testing.T) {
	fake := setup(t, map[string]int{"acme": 1})

	if isProjectInactive() {
		t.Fatal("open project reported inactive")
	}
	if got := fake.take(); !equal(got, []string{"acme-web-db1", "acme-web", "acme"}) {
		t.Fatalf("first lookup requested %v", got)
	}

	if isProjectInactive() {
		t.Fatal("open project reported inactive")
	}
	if got := fake.take(); !equal(got, []string{"acme"}) {
		t.Fatalf("cached lookup requested %v, want only acme", got)
	}
}

func TestCachedProjectClosed(t *testing.T) {
	fake := setup(t, map[string]int{"acme": 1})
	isProjectInactive()
	fake.take()

	fake.projects["acme"] = redmineProjectStatusClosed
	if !isProjectInactive() {
		t.Fatal("closed project not reported inactive")
	}
	if ProjectIdentifier != "acme" {
		t.Fatalf("ProjectIdentifier = %q", ProjectIdentifier)
	}
	if got := fake.take(); !equal(got, []string{"acme"}) {
		t.Fatalf("requested %v", got)
	}
}

func TestCachedProjectGoneFallsBack(t *testing.T) {
	fake := setup(t, map[string]int{"acme": 1})
	isProjectInactive()
	fake.take()

	// Project renamed: the cache is dropped and the full list is tried again.
	delete(fake.projects, "acme")
	fake.projects["acme-web"] = 1
	if isProjectInactive() {
		t.Fatal("open project reported inactive")
	}
	if got := fake.take(); !equal(got, []string{"acme", "acme-web-db1", "acme-web"}) {
		t.Fatalf("requested %v", got)
	}
	if data, _ := os.ReadFile(projectCacheFile); strings.TrimSpace(string(data)) != "acme-web" {
		t.Fatalf("cache = %q, want acme-web", data)
	}
}

func TestStaleOrForeignCacheIgnored(t *testing.T) {
	fake := setup(t, map[string]int{"acme": 1})

	// Not a candidate of this host (config changed).
	os.WriteFile(projectCacheFile, []byte("other\n"), 0644)
	isProjectInactive()
	if got := fake.take(); !equal(got, []string{"acme-web-db1", "acme-web", "acme"}) {
		t.Fatalf("foreign cache: requested %v", got)
	}

	// Too old: a more specific project created since must be noticed.
	fake.projects["acme-web"] = 1
	old := time.Now().Add(-projectCacheMaxAge - time.Hour)
	os.Chtimes(projectCacheFile, old, old)
	isProjectInactive()
	if got := fake.take(); !equal(got, []string{"acme-web-db1", "acme-web"}) {
		t.Fatalf("stale cache: requested %v", got)
	}
}
