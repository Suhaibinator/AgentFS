package github

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// An installation identifies itself as its App's bot through GET /app with
// the App JWT, and sends GraphQL to the Enterprise Server endpoint beside the
// REST root with the installation token.
func TestInstallationForgeViewerAndGraphQL(t *testing.T) {
	key, privateKeyPEM := testInstallationKey(t)
	now := time.Now()
	var paths []string
	client := &http.Client{Transport: localTransport(func(req *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		paths = append(paths, req.Method+" "+req.URL.EscapedPath())
		switch req.URL.EscapedPath() {
		case "/api/v3/app":
			checkInstallationJWT(t, &key.PublicKey, req.Header.Get("Authorization"), now)
			fmt.Fprint(w, `{"slug":"agentfs-bot"}`)
		case "/api/v3/app/installations/456/access_tokens":
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"token":"installation-token","expires_at":%q}`, now.Add(time.Hour).Format(time.RFC3339))
		case "/api/graphql":
			if req.Header.Get("Authorization") != "Bearer installation-token" {
				t.Error("GraphQL request did not carry the installation token")
			}
			fmt.Fprint(w, `{"data":{"viewer":{"login":"agentfs-bot"}}}`)
		default:
			t.Errorf("unexpected request %s", req.URL)
			w.WriteHeader(http.StatusNotFound)
		}
		return w.Result(), nil
	})}
	app, err := NewInstallation(InstallationConfig{
		APIBaseURL: "https://ghe.example/api/v3", AppID: 123, InstallationID: 456, PrivateKeyPEM: privateKeyPEM, Client: client,
	})
	if err != nil {
		t.Fatal(err)
	}
	app.tokens.now = func() time.Time { return now }
	viewer, err := app.Viewer(context.Background())
	if err != nil || viewer.Login != "agentfs-bot[bot]" || !viewer.IsBot {
		t.Fatalf("Viewer = %+v, %v", viewer, err)
	}
	status, err := app.AuthStatus(context.Background())
	if err != nil || status.Method != "GitHub App installation" || status.Host != "ghe.example" {
		t.Fatalf("AuthStatus = %+v, %v", status, err)
	}
	if err := app.graphQL(context.Background(), "query Probe { viewer { login } }", nil, nil); err != nil {
		t.Fatal(err)
	}
	// Other paths outside the REST root stay refused.
	if _, err := app.forge.graphql.Do(context.Background(), http.MethodPost, "/other", nil, nil, nil); err == nil {
		t.Fatal("installation transport sent credentials outside its scope")
	}
}
