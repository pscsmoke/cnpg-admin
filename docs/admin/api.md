# HTTP API

The web dashboard runs on an HTTP API, and scripts can use the same API.
Its versioned form is `/api/v1`. The OpenAPI 3.1 document is
[`docs/reference/openapi.json`](../reference/openapi.json), and a running
server also serves it at `/api/v1/openapi.json`.

**Versioning.** Paths under `/api/v1` keep their shape within v1: fields may
be added, but none are removed or renamed. A breaking change gets `/api/v2`,
with v1 kept alongside it for at least one release. Every v1 response carries
`API-Version: v1`. The unversioned `/api/...` paths belong to the dashboard
and follow the newest version.

## Authentication

Send `Authorization: Bearer TOKEN`.

- **Single user** (`cnpg-admin serve`): the token is the session token from the
  link the server prints. Set `CNPG_ADMIN_TOKEN` (at least 32 characters, such
  as `openssl rand -hex 32`) before starting the server, so the token stays the
  same across restarts.
- **Team mode** (`--auth oidc`): an OIDC ID token that your identity provider
  issued to the dashboard's client ID. It is mapped to a Kubernetes user and
  groups exactly as a browser sign-in is, and every call is impersonated as
  that person, so RBAC applies.

Requests with a bearer token skip the dashboard's CSRF checks, since browsers
never add this header on their own.

## Changes: plan, then apply

Every change takes two calls, as in the dashboard:

1. `POST .../plan` checks the change with the Kubernetes API server (a dry run,
   so admission webhooks see it) and returns a **Plan**: `id`, `title`,
   `details`, `diff`, `warnings`, `steps`, `manifest`, and `confirm` when the
   change needs the name typed back.
2. `POST /api/v1/plans/{id}/apply` with `{"confirm": "..."}` applies exactly
   what was checked. Plans expire after 10 minutes, apply once, and belong to
   the person who made them. Both calls are audited.

```sh
API=http://127.0.0.1:8484/api/v1
AUTH="Authorization: Bearer $CNPG_ADMIN_TOKEN"
C=$API/clusters/my-context/db/pg-main

curl -s -H "$AUTH" "$API/fleet" | jq '.counts'
curl -s -H "$AUTH" "$C/tuning?workload=oltp" | jq '.suggestions[] | {name, suggested}'

plan=$(curl -s -H "$AUTH" -H 'Content-Type: application/json' \
  -d '{"set":{"work_mem":"16MB"}}' "$C/config/plan")
echo "$plan" | jq '{title, diff, warnings}'
curl -s -H "$AUTH" -H 'Content-Type: application/json' \
  -d "{\"confirm\": $(echo "$plan" | jq .confirm)}" "$API/plans/$(echo "$plan" | jq -r .id)/apply"
```

Errors come back as `{"error": "...", "code": "..."}` with an HTTP status:
401 for an unknown token, 403 when RBAC refuses, 404, 409 when the object
changed since it was read, 422 when the change is invalid.

## What is typed

The OpenAPI document lists every endpoint with its path parameters. Request
and response bodies are fully typed for the endpoints scripts use most: the
fleet, cluster detail, config, tuning, Services, slots, scheduling,
maintenance, cluster creation, and every Plan. The other endpoints are listed
with a generic JSON object; their bodies are what the dashboard sends and
receives, and the CLI's `-o json` output uses the same types.
