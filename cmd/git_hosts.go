package cmd

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/giantswarm/skill-manager/internal/server"
	"github.com/giantswarm/skill-manager/internal/skills"
)

// gitHostTimeout bounds one request to a Git host.
const gitHostTimeout = 30 * time.Second

// typeGitLab is the type of a self-managed GitLab instance or gitlab.com.
const typeGitLab = "gitlab"

// gitHostConfig is one item of --git-hosts: a Git host skill sources may live
// on besides github.com, with the block of its type.
type gitHostConfig struct {
	// Name is a DNS label: the segment of the host's connect URL.
	Name string `json:"name"`
	Type string `json:"type"`
	URL  string `json:"url"`
	// CAFile adds a CA bundle for a host with a private certificate.
	CAFile string        `json:"caFile,omitempty"`
	GitLab *gitLabConfig `json:"gitlab,omitempty"`
}

// gitLabConfig is what a GitLab host needs besides its URL.
type gitLabConfig struct {
	OAuth struct {
		Client oauthClientConfig `json:"client"`
	} `json:"oauth"`
}

// oauthClientConfig is the OAuth application registered at a host.
type oauthClientConfig struct {
	ID         string `json:"id"`
	SecretFile string `json:"secretFile"`
}

// gitHost is a configured GitLab host and how it is reached; oauthClient is
// nil when only its public projects are read.
type gitHost struct {
	gitlab      *skills.GitLab
	client      *http.Client
	oauthClient *oauthClientConfig
}

// parseGitHosts reads --git-hosts. An unknown field is refused: a misspelled
// one would leave a host without its OAuth client.
func parseGitHosts(value string) ([]gitHost, error) {
	if strings.TrimSpace(value) == "" {
		return nil, nil
	}
	var configs []gitHostConfig
	decoder := json.NewDecoder(bytes.NewReader([]byte(value)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&configs); err != nil {
		return nil, fmt.Errorf("--git-hosts: %w", err)
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("--git-hosts: more than one JSON value")
	}
	hosts := make([]gitHost, 0, len(configs))
	for i, config := range configs {
		host, err := config.build()
		if err != nil {
			return nil, fmt.Errorf("--git-hosts[%d]: %w", i, err)
		}
		for _, other := range hosts {
			if other.gitlab.Host().Name == host.gitlab.Host().Name || other.gitlab.Overlaps(host.gitlab) {
				return nil, fmt.Errorf("--git-hosts[%d]: %s has the name or the URL of another host", i, config.Name)
			}
		}
		hosts = append(hosts, host)
	}
	return hosts, nil
}

func (c gitHostConfig) build() (gitHost, error) {
	if c.Type != typeGitLab {
		return gitHost{}, fmt.Errorf("git host %q has type %q: only %s is supported", c.Name, c.Type, typeGitLab)
	}
	client, err := server.NewHTTPClient(c.CAFile, gitHostTimeout)
	if err != nil {
		return gitHost{}, fmt.Errorf("git host %s: %w", c.Name, err)
	}
	instance, err := skills.NewGitLab(skills.GitLabConfig{Name: c.Name, URL: c.URL, HTTPClient: client})
	if err != nil {
		return gitHost{}, err
	}
	host := gitHost{gitlab: instance, client: client}
	if c.GitLab != nil {
		oauth := c.GitLab.OAuth.Client
		if oauth.ID == "" || oauth.SecretFile == "" {
			return gitHost{}, fmt.Errorf("git host %s: gitlab.oauth.client needs id and secretFile", c.Name)
		}
		host.oauthClient = &oauth
	}
	return host, nil
}
