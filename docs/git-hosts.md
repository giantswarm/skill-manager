# Git hosts

A skill source is a repository on github.com or a project on a GitLab instance the operator configured in the chart's `gitHosts`. The URL picks the host; a URL on no configured host is refused before any request.

| | github.com | GitLab (`type: gitlab`) |
|---|---|---|
| Configured in | `github` | `gitHosts` |
| Repository URL | `https://github.com/<owner>/<repo>` | `<url>/<group>/…/<project>`, groups of any depth |
| Public | read with the skills GitHub App | read without a credential |
| Not public | read with the App, for a person GitHub lets read it | read with the person's own token only |
| Connect URL | `<oauth issuer>/connect/github` | `<oauth issuer>/connect/<name>` |

Refs, paths, commits and plugins behave the same on both.

## Adding a GitLab instance

1. In GitLab, create an OAuth application (instance, group or user owned): confidential, scope `read_api`, redirect URI `<oauth issuer>/connect/<name>/callback`.
2. Store its secret in a Secret in the release namespace.
3. Configure the host and its projects:

```yaml
gitHosts:
  - name: corp
    type: gitlab
    url: https://gitlab.example.com:8443
    caSecretRef:            # only for a private CA
      name: corp-ca
      key: ca.crt
    gitlab:
      oauth:
        client:
          id: <application id>
          secretKeyRef:
            name: skill-manager-gitlab
            key: clientSecret
sources:
  - https://gitlab.example.com:8443/platform/ai/skills
```

Without `gitlab.oauth.client` only the host's public projects can be read.

`name` identifies the people's grants. Use a new one when `url` changes to another instance. Set `oauth.storage.type: valkey` to keep the grants over a restart.

## Who sees a project

- GitLab's `internal` visibility is not public: like `private`, it needs the person's own grant.
- GitLab is asked on every call whether the person can read the repository. What was read at a commit is reused only after that.
- For a person who cannot read it, a project that exists and one that does not get the same answer, also when the project is a configured source and the person names it.
- A listing of every source leaves out the ones the person cannot read and counts them in `withheld`.
- A listing never asks for a missing authorization by itself: it names the instance in `grantRequired`. `list_skills` with `connect: true` asks for it, with the sign-in link of a pinning call, and then lists what it shows.
- While GitLab does not answer, nobody can tell whether a source is public, so it is withheld as well.
- A token is sent only to the host it was granted for, never along a redirect. A project that moved needs its new URL.

An agent that mounts a skill clones the repository itself, with its own credential: a person's grant here is never handed to an agent. `resolve_skills` answers a GitLab repository with the URL it is cloned at, `<project>.git`: GitLab redirects a clone of the URL without `.git`, and an agent whose egress is limited to the repository's path cannot follow.
