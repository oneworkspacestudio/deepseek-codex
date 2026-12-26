# Management API v1

Relative to the application's origin or configured Workspace route. Private routes require a valid owner session. Mutations require the exact browser origin and the session's `X-CSRF-Token`. Supply the `X-Workspace-Expected-Account` header to guard against acting after account changes. Errors have an `error` string and sensitive responses are marked no-store.

| Method and path | Contract |
| --- | --- |
| GET `/healthz` | Minimal dashboard/SQLite liveness and application version. |
| GET `/api/v1/status` | Private worker state and version, DeepSeek configuration status, daily allowance, project folder and last lifecycle job. |
| GET `/api/v1/audit` | Up to 30 latest administrative actions. |
| POST `/api/v1/provider/models` | Optional `key` to validate or use the saved key. Returns model IDs from the official catalog. |
| PUT `/api/v1/provider` | `key`, `model`, `dailyRequests`, `proof`. Empty key preserves the credential. `clear: true` revokes local storage after owner verification. |
| POST `/api/v1/runtime/{action}` | `install`, `start`, `stop` or `restart`. Returns 202 with a job observed through status polling. |
| POST `/api/v1/tasks` | `prompt`, optional `file`, and explicit `consent: true`. Returns 202 with a bounded task job ID. |
| GET `/api/v1/jobs/{id}` | Returns the task state, available output and reported token counts. Poll while a task runs. |
| POST `/api/v1/jobs/{id}/cancel` | Requests cancellation of the active owned task. |

Raw Codex RPC is private stdio. The typed worker channel is Windows-local and uses credentials unavailable to the browser. No arbitrary origin, CLI argument, script, filesystem endpoint or provider URL is accepted.
