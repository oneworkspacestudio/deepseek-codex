# Compatibility and acceptance

Test date 26 December 2026. Windows 11 Home x64, build 22631. Codex CLI 0.180.0 pinned from the official Windows x64 package. The proof used task-owned Windows data on the existing host.

| Gate | Result |
| --- | --- |
| Official native Windows Codex package | SHA-256 verified. Login status reported signed out in a fresh profile. |
| Scoped fallback on Windows | Pass with synthetic DeepSeek. The native app-server streamed text, read an approved test file through the typed tool, sent that content in a follow-up request and rejected altered runtime payloads. |
| Standalone lifecycle | Pass on the exact release EXE. Browser setup, offline runtime install, worker start, logout, independent dashboard process restart, and uninstall with data retained. Desktop and 390px layouts checked. |
| Remote-control startup | Standalone Windows CLI created its daemon inside the isolated home. The connection failed before enrollment. The native stop command returned stopped. |
| Official consumer mobile enrollment | Unverified. Current OpenAI instructions require desktop-host setup. No handset was attached and no new OpenAI account authorization was granted during the proof. |
| OpenAI / DeepSeek account separation | The fallback uses a distinct DeepSeek-only profile. The gateway's dummy credentials test checks that incoming credentials never reach DeepSeek. Combined native mobile enrollment remains unavailable. |
| DeepSeek official API | Official `/models` responded HTTP 401 without credentials. Live API inference, billing, Flash/Pro tool behavior, image support and real-device persistence require owner credentials and hardware. |
| Windows clean machine, reboot and sleep/wake | Unverified. A new profile is distinct from a clean Windows installation. |
| One Workspace managed install and rollback | Pass on Windows x64 with Preview 159. Verified a fresh install, optional My Agent selection, MyAccounts sign-in, a scoped task, and rollback after upgrading from Preview 158. |
| Adoption of an existing standalone data directory | Unverified. |

To close the real-device gates, record the exact host CLI and phone app versions and an upstream-supported enrollment path. Use a clean host and a separate authorized test profile. If headless mobile setup becomes available, test account authorization, pairing, a harmless read-only task, approvals and actual DeepSeek usage before enabling the feature. Repeat after dashboard sign-out, worker restart, reboot, sleep/wake and an extended idle interval. Exercise invalid provider keys, expired codes and independent revocation. Do not reuse the primary Codex configuration.

[OpenAI CLI reference](https://learn.chatgpt.com/docs/cli/reference) · [OpenAI Remote connections](https://learn.chatgpt.com/docs/remote-connections) · [DeepSeek Codex integration](https://api-docs.deepseek.com/quick_start/agent_integrations/codex/)
