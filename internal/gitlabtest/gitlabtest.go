// Package gitlabtest is a fake self-managed GitLab for tests: the API calls
// skill-manager makes, over TLS with a private certificate authority, on its
// own port and below a base path. It answers a project the caller cannot read
// as GitLab does, exactly like one that does not exist.
package gitlabtest

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// GitLab's three visibilities.
const (
	Public   = "public"
	Internal = "internal"
	Private  = "private"
)

// The access tokens of the fake's people. Alice is a member of every private
// project, Bob of none; GitLab no longer accepts Revoked.
const (
	Alice   = "glat-alice"
	Bob     = "glat-bob"
	Revoked = "glat-revoked"
)

const basePath = "/gitlab"

// Project is a project's repository.
type Project struct {
	Visibility string
	// CodeHidden shows the project to everyone who can see it and its code to
	// members only.
	CodeHidden bool
	// DefaultBranch is main when empty.
	DefaultBranch string
	// Refs are the branches and tags with the commit each points at.
	Refs map[string]string
	// Commits are the files of each commit, by path.
	Commits map[string]map[string]string
}

// Request is one call the fake received.
type Request struct {
	Method string
	Path   string
	Query  url.Values
	// Token is the bearer token, "" for an anonymous call.
	Token string
}

// Server is the fake. Change its projects only between calls.
type Server struct {
	// Projects by full path.
	Projects map[string]*Project
	// EmptyTrees answers an empty list for a directory that does not exist,
	// as GitLab before 17.7 does.
	EmptyTrees bool

	server   *httptest.Server
	mu       sync.Mutex
	requests []Request
	answer   func(http.ResponseWriter, *http.Request) bool
}

// New starts a fake with projects. It stops with the test.
func New(t *testing.T, projects map[string]*Project) *Server {
	t.Helper()
	s := &Server{Projects: projects}
	s.server = httptest.NewTLSServer(s)
	t.Cleanup(s.server.Close)
	return s
}

// URL is the web URL, with the port and the base path.
func (s *Server) URL() string { return s.server.URL + basePath }

// Client trusts the fake's certificate authority.
func (s *Server) Client() *http.Client { return s.server.Client() }

// CAFile is the fake's certificate authority as a PEM file.
func (s *Server) CAFile(t *testing.T) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "ca.crt")
	block := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: s.server.Certificate().Raw})
	if err := os.WriteFile(file, block, 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

// Answer lets f answer calls before the fake does; f reports whether it did.
// nil ends it.
func (s *Server) Answer(f func(http.ResponseWriter, *http.Request) bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.answer = f
}

// Status answers every call with status until Answer(nil).
func (s *Server) Status(status int) {
	s.Answer(func(w http.ResponseWriter, _ *http.Request) bool {
		w.WriteHeader(status)
		return true
	})
}

// Requests are the calls received since the last Requests.
func (s *Server) Requests() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.requests
	s.requests = nil
	return out
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	s.mu.Lock()
	s.requests = append(s.requests, Request{Method: r.Method, Path: r.URL.EscapedPath(), Query: r.URL.Query(), Token: token})
	answer := s.answer
	s.mu.Unlock()
	if answer != nil && answer(w, r) {
		return
	}
	// A project path is one escaped segment; GitLab refuses it split.
	segments := strings.Split(strings.TrimPrefix(r.URL.EscapedPath(), basePath+"/api/v4/"), "/")
	if token != "" && token != Alice && token != Bob {
		refuse(w, http.StatusUnauthorized)
		return
	}
	if segments[0] != "projects" || len(segments) < 2 {
		refuse(w, http.StatusNotFound)
		return
	}
	project, member := s.visible(unescape(segments[1]), token)
	switch {
	case project == nil:
		refuse(w, http.StatusNotFound)
	case len(segments) == 2:
		writeJSON(w, map[string]any{"id": 1, "path_with_namespace": unescape(segments[1]), "default_branch": project.defaultBranch()})
	case project.CodeHidden && !member:
		refuse(w, http.StatusForbidden)
	case segments[2] == "repository" && len(segments) > 3:
		project.serve(w, r, segments[3:], s.EmptyTrees)
	default:
		refuse(w, http.StatusNotFound)
	}
}

// visible is the project at name when token's holder can see it, and whether
// they are a member. Paths are case-insensitive.
func (s *Server) visible(name, token string) (*Project, bool) {
	for path, project := range s.Projects {
		if !strings.EqualFold(path, name) {
			continue
		}
		member := token == Alice
		if project.Visibility == Public || member || (project.Visibility == Internal && token != "") {
			return project, member
		}
	}
	return nil, false
}

func (p *Project) defaultBranch() string { return cmp.Or(p.DefaultBranch, "main") }

func (p *Project) serve(w http.ResponseWriter, r *http.Request, segments []string, emptyTrees bool) {
	switch {
	case segments[0] == "commits" && len(segments) == 2:
		commit := p.commit(unescape(segments[1]))
		if commit == "" {
			refuse(w, http.StatusNotFound)
			return
		}
		writeJSON(w, map[string]any{"id": commit})
	case segments[0] == "tree":
		p.tree(w, r, emptyTrees)
	case segments[0] == "files" && len(segments) >= 2:
		content, ok := p.Commits[p.commit(r.URL.Query().Get("ref"))][unescape(segments[1])]
		switch {
		case !ok:
			refuse(w, http.StatusNotFound)
		case len(segments) == 3 && segments[2] == "raw":
			_, _ = io.WriteString(w, content) //nolint:gosec // a test fake, no browser reads it
		case r.Method == http.MethodHead:
			w.Header().Set("X-Gitlab-Size", strconv.Itoa(len(content)))
			w.Header().Set("X-Gitlab-Blob-Id", BlobID(content))
		default:
			refuse(w, http.StatusNotFound)
		}
	default:
		refuse(w, http.StatusNotFound)
	}
}

func (p *Project) commit(ref string) string {
	if commit := p.Refs[ref]; commit != "" {
		return commit
	}
	if _, ok := p.Commits[strings.ToLower(ref)]; ok {
		return strings.ToLower(ref)
	}
	return ""
}

// tree answers a page of the recursive tree, directories included, with the
// next page's Link.
func (p *Project) tree(w http.ResponseWriter, r *http.Request, emptyTrees bool) {
	q := r.URL.Query()
	type entry struct {
		ID   string `json:"id"`
		Type string `json:"type"`
		Path string `json:"path"`
	}
	dir := q.Get("path")
	entries := []entry{}
	seen := map[string]bool{}
	for file, content := range p.Commits[p.commit(q.Get("ref"))] {
		if dir != "" && !strings.HasPrefix(file, dir+"/") {
			continue
		}
		entries = append(entries, entry{ID: BlobID(content), Type: "blob", Path: file})
		for parent := path.Dir(file); parent != "." && parent != dir && !seen[parent]; parent = path.Dir(parent) {
			seen[parent] = true
			entries = append(entries, entry{ID: BlobID(parent), Type: "tree", Path: parent})
		}
	}
	if len(entries) == 0 && (!emptyTrees || p.commit(q.Get("ref")) == "") {
		refuse(w, http.StatusNotFound)
		return
	}
	slices.SortFunc(entries, func(a, b entry) int { return strings.Compare(a.Path, b.Path) })
	start, _ := strconv.Atoi(q.Get("page_token"))
	size, _ := strconv.Atoi(q.Get("per_page"))
	end := min(start+size, len(entries))
	if end < len(entries) {
		q.Set("page_token", strconv.Itoa(end))
		w.Header().Set("Link", fmt.Sprintf(`<https://gitlab.invalid/tree?%s>; rel="next"`, q.Encode()))
	}
	writeJSON(w, entries[start:end])
}

// BlobID is the id the fake gives content.
func BlobID(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:20])
}

func refuse(w http.ResponseWriter, status int) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"message": fmt.Sprintf("%d %s", status, http.StatusText(status))})
}

func writeJSON(w http.ResponseWriter, body any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(body)
}

func unescape(segment string) string {
	value, err := url.PathUnescape(segment)
	if err != nil {
		return ""
	}
	return value
}
