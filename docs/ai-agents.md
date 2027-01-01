# Operating Arkeep with an AI agent

Arkeep needs no plugin or MCP server for an AI agent to work with it. Every
Arkeep server describes its own API in two documents that any agent able to
make HTTP requests can read:

- **`/llms.txt`**, for example `https://backup.example.com/llms.txt`: a plain
  text guide in the [llms.txt](https://llmstxt.org) format. It explains how to
  authenticate, which credential each task needs, the main endpoints with
  examples, step by step recipes (add a destination, create a policy, run a
  backup and follow the job, list snapshots, restore a file), the error format
  and the safety rules an agent must follow.
- **`/api/v1/openapi.json`**: an OpenAPI 3.1 description of the same
  endpoints, for tools that generate clients or validate requests.

Both are static: they describe the API of the running version and contain no
data about your server, so they are served without authentication.

## Getting started

1. In Arkeep, open your profile (or, as an admin, Settings > API Tokens) and
   find **Use with an AI agent**. Copy the starter prompt: it already holds
   this server's address.
2. Create an API token in the API tokens section of your profile, with the
   smallest scope the agent needs, and give it to the agent the way it keeps
   secrets (an environment variable, a secret store). Never paste it into a
   shared chat.
3. Give the agent the starter prompt. It reads `/llms.txt` and starts from
   there.

## What a token allows

An API token has one of three scopes (see
[ADR 0030](adr/0030-scoped-api-tokens-read-operate-and-write.md)):

- `read`: agents, destinations, policies, jobs, job logs, snapshots and the
  dashboard. This covers monitoring and reporting: "which backups failed this
  week", "when did this policy last succeed", "how much space does this
  destination use".
- `operate` (admins only): also run a policy, a retention sweep or an
  integrity check, sync a destination and cancel a job. It changes no
  configuration.
- `write` (admins only): also create and change destinations and policies,
  restore and delete. Setting a destination's credentials, and everything
  about accounts and tokens, still needs a session.

Give an agent the smallest scope for the task at hand, with an expiry, and
prefer reviewing its plan before it changes anything. Every change made with
a token is in the audit log with the token's name.

## Safety

`/llms.txt` tells agents to:

- use the smallest token scope;
- check which snapshots a retention rule would remove before enabling or
  tightening it, and preview it before it covers a whole repository, since
  retention cannot be undone;
- never delete a destination that policies still use, and never delete
  snapshots, policies or destinations, or restore in place, unless asked;
- never print credentials, repository passwords or tokens.

These rules are guidance for the agent, not a security boundary. The
boundary is the credential you hand it: a `read` token cannot change
anything, and an `operate` token cannot change the configuration, whatever
the agent does.

## Keeping the description accurate

The files live in `server/internal/api/agentdocs/`. The tests in
`agentdocs_test.go` compare them with the code: every endpoint either document
names must be a route, the fields in the OpenAPI document must be the ones the
handlers read and write, and the operations it marks as open to an `operate`
token must be the ones the server lets such a token make.
