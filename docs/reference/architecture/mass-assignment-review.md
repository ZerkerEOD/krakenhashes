# Mass Assignment Review — Request-to-Struct Binding (2026-12)

Scope: the highest-trust HTTP endpoints that decode request bodies, per the
2026-12 security triage (Rafter "mass assignment" class, 107 findings).
Verdict: **no privilege, ownership, or role escalation found**. The codebase
already follows the safe pattern; one structural recommendation below.

## Pattern found (safe)

Handlers decode into explicit, small request structs — anonymous DTOs or
dedicated request types — never into domain models directly, except where
noted. Server-owned values come from the auth context, the path, or the
database, not the body.

| Endpoint | Request type | Server-owned fields |
|---|---|---|
| `POST /admin/users` (user_handler.go) | explicit DTO | role validated to `admin\|user`; system role reserved |
| `PATCH /admin/users/{id}` | explicit DTO (pointers) | ID from path; system users immutable; role enum validated |
| `POST /api/user/webhooks` (user/webhooks.go) | explicit DTO | owner from auth context (`models.NewUserWebhook(userID, …)`); retry/timeout bounds-checked |
| `POST /api/jobs/{hashlist}` create (user_jobs.go) | explicit DTOs | job ID server-generated; user from context; preset config loaded from DB by ID |
| `PATCH /api/jobs/{id}` | 3-field DTO | priority bounded by system setting; max-agents resolved server-side |
| Agent registration (registration.go) | explicit `RegistrationRequest` | agent ID, status, API key, cert serial all server-generated |

## Preset job endpoints (the embedded-model exception)

`presetJobRequest` (routes/admin_jobs_handlers.go) embeds `models.PresetJob`
directly. Consequences, all currently safe:

- **Create**: the repository INSERT does not consume `params.ID` — the
  database generates it (`RETURNING id`). A client-supplied `id` is ignored.
- **Update**: keyed by the path parameter; the body's `ID` is not used to
  select the row.
- **Keyspace fields** (`keyspace`, `effective_keyspace`,
  `is_accurate_keyspace`, `multiplication_factor`): client-settable, but this
  is the documented recalculation flow and the endpoint is admin-only —
  within the trust boundary.

## Recommendation (structural, not urgent)

Embedding `models.PresetJob` in a request struct means every field added to
the model in future — including anything server-owned — silently becomes
client-settable. If the model grows auth/ownership/audit fields, switch
`presetJobRequest` to an explicit DTO first. The same applies to any new
endpoint: prefer the explicit-DTO pattern the rest of the handlers already
use.

## Method

Reviewed every `json.NewDecoder(...).Decode(&…)` site in
`handlers/admin/`, `handlers/user/`, `handlers/jobs/`, `handlers/api/v1/`
and `handlers/registration.go` for: decode target type, whether domain
models are bound directly, and whether IDs/owner/role/flags can be set via
extra JSON keys.
