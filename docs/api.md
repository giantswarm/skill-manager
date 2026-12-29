# REST API

The MCP tools' semantics over HTTP ([tools.md](tools.md)), on the same port (8080).

## Auth

With `oauth.enabled`, the portal and agent-manager use the person's Dex ID token as the bearer. Configure the Dex issuer and accepted audiences in `oauth.resourceServer.trustedIssuers` and set `oauth.resourceServer.requireResourceAccessTokens: false`.

`github.app.secretName` supplies the App installation credentials for discovering and reading private sources. With `github.oauth.client`, the person authorizes the App so GitHub can check their own repository access. Set `github.oauth.client.id` and `github.oauth.client.secretKeyRef`. Existing `github.oauthClient` settings still work. With `github.oauth.tokenExchange`, skill-manager can also fetch a person's grant from muster's RFC 8693 broker. Public repositories need no user grant.

A source may also be a project on a GitLab instance of `gitHosts` ([git-hosts.md](git-hosts.md)). A project that is not public is read with the person's own grant of that instance. What this page says of a missing or refused GitHub grant holds for each instance, with its `name` as the `app` and its own `connectUrl`.

A bearer authentication failure returns `401` with a `WWW-Authenticate: Bearer` challenge that names the protected resource metadata (`resource_metadata`, RFC 9728 section 5.1). For a refused bearer the challenge and the JSON body carry `error` (`invalid_token`) and `error_description` (RFC 6750 section 3); without a bearer the body is `{}`. A valid bearer that yields no ID token of the OpenID Provider people sign in with is refused the same way. Every other refusal is a JSON `{"error": "..."}` with the cause. A missing GitHub grant is not a bearer problem: it is `403` with `"code": "grant_required"`, `apps: [app]` and `message`, as muster's MCP `grant_required` result names them. With direct GitHub OAuth, it also carries `connectUrl`: the person opens it in their browser, signs in as themselves and authorizes skill-manager's GitHub App, then calls again. The MCP tools never put that URL in a result: they answer with a URL mode elicitation of it (an `input_required` result under MCP 2026-07-28, `-32042` before), and a 2026-07-28 retry that accepted it waits for the grant (`--github-grant-wait`, which the chart sets 10 seconds below muster's call timeout) before asking again. A retry that accepted it reads only skill-manager's grant, never muster's again. When GitHub refuses the stored grant's token (`401`), skill-manager drops that grant, unless a new one replaced it since, and asks again. With direct GitHub OAuth, a 2025-11-25 client's MCP session is kept, bound to the caller that opened it, so the URL mode elicitation it declared at `initialize` reaches its calls; a 2026-07-28 request declares it on each request and stays stateless.

## Endpoints

| Call | Answer |
|---|---|
| `GET /v1/sources` | `{"sources": [{url, ref, path, readOnly, commit, error}], partial, withheld, grantRequired: {app}, note}`: each ref's commit, cached up to `cacheTTL`; no skills read |
| `GET /v1/skills?source=<url>&refresh=true` | `{"repositories": [{repoUrl, ref, path, readOnly, commit, private, truncated, error, stale, fetchedAt, skills: [{name, description, path, tags}], plugins: [{name, path, format, skills: [{name, description}]}]}], partial, withheld, grantRequired: {app}, note}` |
| `POST /v1/resolve` | the request's items pinned |
| `GET /v1/skills/content?url=<url>&commit=<sha>&path=<dir>` | `{repoUrl, path, commit, name, description, tags, instructions, files: [{path, size, sha}], filesTruncated}` |
| `GET /v1/skills/content/file?url=<url>&commit=<sha>&path=<dir>&file=<file>` | `{path, size, sha, binary, truncated, content}` |
| `GET /healthz`, `GET /readyz` | `ok` |

`GET /v1/skills`: `source` is any repository on github.com or a host of `gitHosts` (a configured one keeps its ref and path); one that does not exist and one you cannot read get the same `error`. A repository that cannot be read is still `200`, with `error` on that repository; with a good listing before, `stale: true` and that listing. A failed read is retried after 30 seconds; `refresh` re-reads a listing older than 10 seconds.

A plugin is a directory with a root `plugin.json` (`format: agent-plugins`, an Agent Plugins package; `skills` are the skills directly under its `skills/`, which an agent selects by name) or a `.claude-plugin/plugin.json` (`format: claude-code`, loaded whole; `skills` is empty). A directory with both is `agent-plugins`. A hidden directory (`.claude-plugin`, `.codex-plugin`, `.cursor-plugin`) is its parent's manifest, never a package.

A configured private repository the caller cannot read, or cannot yet (no GitHub grant), is left out of both listings without its URL: `partial: true` and `withheld` count them, `grantRequired.app` names the App to grant (`github.oauth.tokenExchange.audience`) when a missing grant left any out, and `note` says the same in words. A configured source whose visibility could not be read (GitHub failed, or the skills GitHub App cannot see it) is still listed with its `error`, as a public one would be; one on a GitLab instance is withheld. A listing never answers a missing grant with an error.

`GET /v1/skills/content` and `/content/file` read one skill at a full commit id (`400` otherwise), below a configured source (`400` otherwise), a private repository only for a caller who can read it (`403`; without the person's GitHub grant, `403` with `"code": "grant_required"` and `apps: [app]`, and the MCP tool answers `{"status": "grant_required", "apps": [app]}`). `instructions` is the SKILL.md body below the frontmatter. `files` lists the skill directory, SKILL.md first, at most 200 (`filesTruncated`); a file below a nested SKILL.md is that skill's. A file must be one of the skill's files, listed or past the cap (`404` otherwise); `content` is set only for a UTF-8 text file of at most 512 KiB (`binary` by extension, a NUL byte in the first 8000 bytes or invalid UTF-8; `truncated` past the size). At most four reads go to GitHub at once; a read that waits more than 30 seconds is a `502`. A skill at a commit is cached, a missing one for 5 minutes; a file is read from GitHub on each call.

## `POST /v1/resolve`

```json
{"skills": [{"name": "x", "path": "skills/x", "git": {"url": "https://github.com/o/r", "ref": "v1"}},
            {"name": "y", "oci": {"ref": "reg/repo:tag"}}],
 "plugins": [{"path": "plugins/p", "skills": ["a"], "claudeFormat": true, "git": {"url": "https://github.com/o/r"}}]}
```

- A git item is pinned to its ref's commit: `git.commit` set, `git.ref` dropped. No ref: the ref of the configured source whose `path` holds the item's `path`, else the default branch. A `commit` instead of a ref is kept.
- An OCI item is pinned to `oci.ref` `<repository>@sha256:<digest>`; a given digest is kept, its tag dropped.
- The person-can-read check runs inside: every git repository must be readable by the caller (public, or its host lets the person read it). No separate check is needed. A private repository without the person's grant is `403` with `"code": "grant_required"` and `apps: [app]`.
- `path` is cleaned (`./a//b/` is `a/b`, `.` is the root) and returned cleaned; an absolute path or one with `..` is refused.
- The item's `path` must exist at the commit; a commit, given or as the ref, must exist.
- An OCI item must come from an allowed registry (`oci.registries`), also one given by digest.
- The first refused item fails the whole call.
- A git plugin is answered with `claudeFormat` (a `.claude-plugin/plugin.json` and no root `plugin.json`); `claudeFormat: true` in the request refuses one that is not.

Errors: `{"error": "...", "item": <index>, "list": "skills" | "plugins", "code": "grant_required", "apps": ["..."], "message": "...", "connectUrl": "..."}`; `item` and `list` name the refused item, `error` is the cause alone; `code`, `apps` and `message` are set only for a missing grant, `connectUrl` only when skill-manager keeps the grant.

| Status | When |
|---|---|
| `400` | invalid item or body, unresolvable reference, not a Claude Code plugin when asked |
| `401` | no or invalid bearer |
| `403` | the person cannot read the repository; with `code: grant_required`, the person has not granted the Apps in `apps` |
| `404` | repository, ref, path or image tag not found |
| `502` | GitHub, GitLab or the registry failed |

## Changes from agent-manager's in-process pinning

Intended, stricter than agent-manager before:

- The read check applies to every git item, also on `refreshSkills`.
- The path of every git item must exist at its commit; a given commit must exist.
- An OCI digest must come from an allowed registry.
- A git plugin's format is checked on every resolve (`claudeFormat`).
