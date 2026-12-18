package githubapp

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

// An installation token stands for the installation's current grant, so a
// minted token is reused for at most 250 ms (the freshness limit for cached
// authorization state), per installation and repository. A failed mint is not
// reused.
func TestInstallationTokenIsReusedForAtMost250ms(t *testing.T) {
	var mu sync.Mutex
	mints := map[string]int{}
	fail := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Repositories []int64 `json:"repository_ids"`
		}
		json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		defer mu.Unlock()
		if fail {
			fail = false
			http.Error(w, "unavailable", http.StatusBadGateway)
			return
		}
		key := fmt.Sprintf("%s %v", r.URL.Path, body.Repositories)
		mints[key]++
		json.NewEncoder(w).Encode(map[string]any{"token": fmt.Sprintf("synthetic-%s-%d", key, mints[key]), "expires_at": time.Now().Add(time.Hour)})
	}))
	defer server.Close()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	g := &Client{Config: Config{AppID: "123"}, key: key, HTTP: server.Client(), API: server.URL, contents: "read"}
	ctx := context.Background()
	token := func(installation, repo int64) string {
		t.Helper()
		v, err := g.Token(ctx, installation, repo)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	count := func(want map[string]int) {
		t.Helper()
		mu.Lock()
		defer mu.Unlock()
		if fmt.Sprint(mints) != fmt.Sprint(want) {
			t.Fatalf("GitHub minted %v, want %v", mints, want)
		}
	}
	first := token(7, 42)
	if again := token(7, 42); again != first {
		t.Fatalf("token within 250 ms = %q, want the reused %q", again, first)
	}
	token(7, 43)
	token(8, 42)
	count(map[string]int{"/app/installations/7/access_tokens [42]": 1, "/app/installations/7/access_tokens [43]": 1, "/app/installations/8/access_tokens [42]": 1})

	time.Sleep(300 * time.Millisecond)
	if later := token(7, 42); later == first {
		t.Fatal("a token older than 250 ms was reused")
	}
	count(map[string]int{"/app/installations/7/access_tokens [42]": 2, "/app/installations/7/access_tokens [43]": 1, "/app/installations/8/access_tokens [42]": 1})

	time.Sleep(300 * time.Millisecond)
	mu.Lock()
	fail = true
	mu.Unlock()
	if _, err := g.Token(ctx, 7, 42); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("failed mint = %v, want unavailable", err)
	}
	token(7, 42)
	count(map[string]int{"/app/installations/7/access_tokens [42]": 3, "/app/installations/7/access_tokens [43]": 1, "/app/installations/8/access_tokens [42]": 1})
}
