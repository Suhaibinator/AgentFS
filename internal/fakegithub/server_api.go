package fakegithub

import (
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
)

// Owner: group G4 (gh api). gh api reuses the REST routes registered by the
// other domains. Repository paths that no domain serves fall through to
// fixtures set with SetAPIFixture (GitHub's 404 when there is none), so
// tests can serve exact bodies, media types, headers and error statuses.

// APIFixture is a canned GET response for gh api tests.
type APIFixture struct {
	// Status defaults to 200.
	Status int
	// ContentType defaults to "application/json; charset=utf-8".
	ContentType string
	Header      http.Header
	Body        string
	// Pages, when set, are served for ?page=1.. with GitHub's Link header,
	// instead of Body. LinkPath names another fixture path for the next
	// links, as GitHub links /repositories/ID/... from /repos/OWNER/NAME/....
	Pages    []string
	LinkPath string
	// Accept, when set, must match the request's Accept header or the
	// fixture answers 415.
	Accept string
}

type apiFixtures struct {
	mu sync.Mutex
	m  map[string]APIFixture
}

var fixtureStates sync.Map // *Server -> *apiFixtures

func (s *Server) fixtures() *apiFixtures {
	v, _ := fixtureStates.LoadOrStore(s, &apiFixtures{m: map[string]APIFixture{}})
	return v.(*apiFixtures)
}

// SetAPIFixture serves f for GET path, an API path such as
// "/repos/octo/hello/releases" or "/repositories/7/releases". A path with a
// query, such as "/repos/octo/hello/git/trees/ID?recursive=1", serves
// requests with exactly that query in place of the fixture for the path.
func (s *Server) SetAPIFixture(path string, f APIFixture) {
	st := s.fixtures()
	st.mu.Lock()
	defer st.mu.Unlock()
	st.m["/"+strings.TrimPrefix(path, "/")] = f
}

func init() {
	HandleREST("GET /repos/{owner}/{repo}/{rest...}", serveFixture)
	HandleREST("GET /repositories/{id}/{rest...}", serveFixture)
}

func serveFixture(s *Server, w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, s.prefix)
	st := s.fixtures()
	st.mu.Lock()
	f, ok := st.m[path+"?"+r.URL.RawQuery]
	if !ok {
		f, ok = st.m[path]
	}
	st.mu.Unlock()
	if !ok {
		NotFound(w)
		return
	}
	if f.Accept != "" && !strings.EqualFold(r.Header.Get("Accept"), f.Accept) {
		writeJSON(w, http.StatusUnsupportedMediaType, map[string]string{"message": "Unsupported 'Accept' header"})
		return
	}
	for name, values := range f.Header {
		w.Header()[http.CanonicalHeaderKey(name)] = values
	}
	contentType := f.ContentType
	if contentType == "" {
		contentType = "application/json; charset=utf-8"
	}
	w.Header().Set("Content-Type", contentType)
	body := f.Body
	if len(f.Pages) > 0 {
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		if page <= 0 {
			page = 1
		}
		if page > len(f.Pages) {
			body = "[]"
		} else {
			body = f.Pages[page-1]
		}
		if page < len(f.Pages) {
			next := *r.URL
			if f.LinkPath != "" {
				next.Path, next.RawPath = s.prefix+f.LinkPath, ""
			}
			last := next
			query := next.Query()
			query.Set("page", strconv.Itoa(page+1))
			next.RawQuery = query.Encode()
			query.Set("page", strconv.Itoa(len(f.Pages)))
			last.RawQuery = query.Encode()
			w.Header().Set("Link", fmt.Sprintf("<https://%s%s>; rel=\"next\", <https://%s%s>; rel=\"last\"", r.Host, next.RequestURI(), r.Host, last.RequestURI()))
		}
	}
	status := f.Status
	if status == 0 {
		status = http.StatusOK
	}
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}
