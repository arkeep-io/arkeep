# 0030. Scoped API tokens: read, operate and write

- **Status:** Proposed
- **Date:** 2026-12-03
- **Deciders:** Arkeep maintainers

Supersedes [0027](0027-read-only-api-tokens-for-programs-that-read-the-api.md)
once accepted.

## Context

[0027](0027-read-only-api-tokens-for-programs-that-read-the-api.md) gave
programs read-only API tokens and left the next step open: "A later scope can
let a token start operations [...]. It will need its own decision: which
operations, and how they are limited."

Programs now need more than reading. Ansible, Terraform or a CI job manage
agents, destinations and policies as code; a Home Assistant automation runs a
policy before an update. Without a token they must log in with a password
([0008](0008-short-lived-jwt-and-refresh-cookie-sessions.md)): a 15-minute
access token and a refresh cookie, which a program has to replay, and which
cannot work at all when the account uses two-factor authentication or OIDC.
The workaround is a local admin without a second factor whose password sits in
the automation's secrets: wider, harder to revoke and harder to audit than a
token.

The constraints that shaped 0027 still hold:

- Objects have no owner. A write on one policy is a write on any policy, and
  policies and destinations decide what runs on the agents and where their
  data goes; hooks run commands on the agents
  ([0009](0009-hooks-and-command-sources-run-on-the-agent-admin-only.md)).
- A credential stored in another program leaks more easily than a browser
  session.
- A token must not be able to turn itself into another credential, or into
  one that outlives its revocation.

## Decision

Everything in 0027 stands, except its rule that the only scope is `read`.
Instead:

- A token has one of three **scopes**, each allowing everything the previous
  one allows. The scope is stored in `api_tokens.scope` (since 000048), chosen
  at creation and fixed afterwards. Tokens created before this decision, and
  tokens created without a scope, are `read`.
  - **`read`**: unchanged. `GET` requests only, with the rights of the `user`
    role whatever the owner's role.
  - **`operate`**: also the requests that start or stop work on what is
    already configured: run a policy, run a destination's retention sweep or
    check, sync a destination's snapshots, cancel a job. It changes no
    configuration. Its requests carry the owner's role.
  - **`write`**: also every other request the owner's role allows, except the
    routes below that take a session only. Its requests carry the owner's
    role.
- **The scope a request needs is decided in one place**, in `Authenticate`,
  from the method and the matched route: `GET` needs `read`; the routes listed
  in `apiTokenOperateRoutes` (keyed by method and chi route pattern) need
  `operate`; anything else needs `write`. A route added without a thought for
  tokens therefore needs `write`, never less. The scope only lets a request
  reach its route: the route's own checks (`RequireRole`, `RequireSession`)
  still apply.
- **A token is capped by its owner's role**, at creation and at every request.
  Only an admin can create an `operate` or `write` token; the role is read from
  the database, not from the session (403 `api_token_scope_forbidden`
  otherwise). A token whose owner is no longer an admin acts as `read` until
  the owner is an admin again. It is not revoked, so a demotion by mistake is
  undone by restoring the role; disabling the owner stops it, as before.
- **Accounts and credentials take a session only** (`RequireSession`),
  whatever the token's scope: API tokens (as in 0027), users, their passwords
  and two-factor resets, the profile (`PATCH /users/me`), two-factor
  enrollment, OIDC providers, and SMTP, which carries password reset links.
  A token that reached them could create an account, take one over or
  redirect a reset link, and so outlive its own revocation.
- **A destination's credentials take a session only too.** A `write` token
  may create and update destinations, but a create or update that carries
  credentials (non-blank values in `credentials`) is refused with 403
  `api_token_forbidden`. Blank credentials keep the stored ones, so a token
  can still rename a destination, change its schedules or turn it off. A token
  that could set credentials could send the backups to storage someone else
  controls, or plant credentials that outlive the token.
- **Every change made with a token is in the audit log.** An entry written
  while serving a token's request records the token (`api_token_id`, and
  `api_token_name` as it was then, migration 000053). A request other than
  `GET` that succeeds without its handler writing an entry (cancelling a job,
  marking notifications as read) gets an `api_token.request` entry with its
  method, route, path and status. A request the token's scope refuses changes
  nothing and is not logged. The audit log can be filtered by token, and the
  GUI shows "via API token" next to the user.
- Refusals are 403 with a code: `api_token_read_only` for a `read` token
  (unchanged), `api_token_scope` for an `operate` token on a route that needs
  `write`, `api_token_forbidden` on a route that takes a session only and on
  a request that sets a destination's credentials.
- The GUI asks for the scope when a token is created, offers `operate` and
  `write` to admins only, and says what each scope may do. The profile and
  Settings → API Tokens show each token's scope.
- The WebSocket still takes a session only.

## Consequences

- Automation can manage Arkeep with a credential it can hold: revocable on
  its own, with an expiry, independent of the user's password, second factor
  and identity provider, and visible in the audit log.
- A leaked `write` token is an admin credential for the backup configuration
  until it is revoked or expires: it can add a policy whose hooks run
  commands on an agent, restore a snapshot to any path of any agent, or delete
  snapshots and destinations. It cannot create accounts or other tokens. The
  GUI says to keep it as safe as an admin password; an expiry is advised.
- An `operate` or `write` token reads with its owner's role, so it reads the
  admin-only routes that remain open to tokens: the audit log, the settings
  other than OIDC and SMTP (secrets are never returned,
  [0007](0007-encrypt-credentials-at-rest.md)), an agent's usage and volumes,
  and a snapshot's file list. A `read` token keeps the `user` role.
- `TestRouter_APITokenScopes` walks every route of the router and checks what
  each scope may do on it, so a new route is classified the day it is added,
  and a new public route must be listed in the test. Moving a route to
  `operate` is a one-line change to `apiTokenOperateRoutes`, reviewed with the
  test.
- Rolling back migration 000053 deletes the tokens whose scope is not `read`:
  earlier versions refuse them anyway.
- To change a token's scope, create a new token and revoke the old one.

## Alternatives considered

- **Resource scopes** (`agents:write`, `policies:write`, ...). Finer, but
  with no owner on objects and hooks on policies, a token that writes policies
  already reaches every agent, so the split isolates little today while it
  multiplies the combinations to test and explain. A scope is stored as a
  string: finer scopes can be added later without a migration if the
  permission model grows owners.
- **Tokens carrying the owner's role, without scopes**: rejected by 0027 for
  read-only programs, and still the wrong default. A Home Assistant
  integration that only reads must not hold an admin credential.
- **Marking routes in `router.go`** instead of a table. chi runs a group's
  middlewares before a route's own `With` middlewares, so `Authenticate`
  cannot see a marker on the route. A marker that lets a token through would
  fail open where it is missing; the table fails closed, and the test checks
  that each of its entries is a route.
- **An `admin` scope that also manages users, OIDC and SMTP**: a token could
  then create an admin account with a password, or send reset links to a mail
  server of its choice, and keep access after its revocation. Left to a
  session; a program that manages users can be a later decision.
- **Service accounts**: as in 0027, more to manage for the same result; an
  admin creates a token with the scope the program needs.
- **OAuth 2 client credentials**: a token endpoint, a client registry and
  short-lived access tokens to rotate, for a single server whose clients only
  need a bearer header, which an API token already is.

## References

- [0027](0027-read-only-api-tokens-for-programs-that-read-the-api.md),
  [0008](0008-short-lived-jwt-and-refresh-cookie-sessions.md),
  [0009](0009-hooks-and-command-sources-run-on-the-agent-admin-only.md),
  [0007](0007-encrypt-credentials-at-rest.md).
- `server/internal/auth/api_token.go` (scopes, `EffectiveAPITokenScope`),
  `server/internal/api/api_token_scopes.go` (`requiredAPITokenScope`,
  `apiTokenOperateRoutes`, `auditAPITokenWrites`),
  `server/internal/api/middleware.go` (`Authenticate`, `RequireSession`),
  `server/internal/api/router.go`,
  `server/internal/db/migrations/000053_api_token_scopes.up.sql`.
- `server/internal/api/router_authz_test.go` (`TestRouter_APITokenScopes`).
- `gui/src/components/users/ApiTokensSection.vue`,
  `gui/src/pages/settings/ApiTokensPage.vue`,
  `gui/src/pages/audit/AuditLogPage.vue`.
