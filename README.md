# My Agent

A native Windows x64 manager for an isolated DeepSeek-powered Codex worker. The standalone preview includes an owner dashboard, a verified native Codex installer, and scoped text tasks through the public Codex app-server protocol.

[Download MyAgent.exe](https://github.com/oneworkspacestudio/deepseek-codex/releases/download/v0.1.0-preview.2/MyAgent.exe) · [Release and checksum](https://github.com/oneworkspacestudio/deepseek-codex/releases/tag/v0.1.0-preview.2) · [Compatibility and acceptance](docs/compatibility.md)

## Set up on Windows

1. Save `MyAgent.exe` to a dedicated folder and open it. It starts a browser dashboard at `http://127.0.0.1:8767`. Complete the one-time owner setup and keep the password for provider changes.
2. Choose **Install Codex**. My Agent downloads and verifies the pinned official Windows x64 package and all extracted files. Choose **Start agent** after installation.
3. Enter a DeepSeek API key, choose **Load live models**, select a model and save it with the owner password. The list checks API-key access. **Test inference** verifies an actual Responses call and can incur usage charges.
4. To inspect a file, copy a reviewed UTF-8 text file into the displayed project folder and enter its filename in **Run a scoped task**. Check the consent box. DeepSeek receives the prompt and can request that one file during the turn.

The dashboard can sign out or close while the worker continues. A task result is held in worker memory for a limited time. This preview runs bounded one-off tasks. It does not persist a chat history, expose general shell execution or connect the official ChatGPT mobile app.

## Background operation

The default data folder is `%LOCALAPPDATA%\One Workspace\My Agent`. Use `--data "C:\path\MyAgentData"` for a dedicated NTFS folder, including in the commands below. Keep the EXE at a stable path when enabling logon startup. Commands that print output can be captured with PowerShell's `Start-Process -Wait -PassThru -RedirectStandardOutput` and a private output file.

| Command | Behavior |
| --- | --- |
| `MyAgent.exe --headless --resume` | Starts the dashboard without opening a browser and resumes a previously enabled worker. |
| `MyAgent.exe --listen 127.0.0.1:8768` | Selects a different local dashboard port. |
| `MyAgent.exe setup-link` | Displays the current one-time local owner setup link for an unattended first launch. |
| `MyAgent.exe install-runtime --archive C:\path\codex-package-x86_64-pc-windows-msvc.tar.gz` | Installs the same verified runtime from a predownloaded file. |
| `MyAgent.exe status` | Checks the private worker without browser authentication. |
| `MyAgent.exe enable-autostart` | Opts in to startup after the current Windows user signs in. |
| `MyAgent.exe disable-autostart` | Removes this profile's logon startup. |
| `MyAgent.exe stop` | Stops the worker and clears its startup preference. |
| `MyAgent.exe uninstall` | Stops the standalone dashboard and worker, then removes its logon registration. Remove the EXE separately. Data remains available for rollback. |

To update a portable install, run `uninstall`, keep the existing private data folder, replace the EXE with a checksum-verified release, and start it. Restore the previous EXE to roll back a compatible version. Project text files can be backed up separately. Provider changes and machine migrations require entering the key again if the original Windows user DPAPI context is unavailable.

## Troubleshooting

- **Port in use** — choose another loopback port with `--listen`.
- **Install fails** — verify sufficient space for roughly 800 MB during setup and access to the [official Codex release](https://github.com/openai/codex/releases/tag/rust-v0.180.0). Restart an interrupted download, or use the offline archive. If an existing runtime directory fails verification, stop My Agent, move that version's runtime folder aside, and reinstall. Keep the app database and profile.
- **DeepSeek credentials or balance** — use **Load live models** and **Test inference**. A verified catalog and successful inference are separate. The local daily request limit counts attempted calls, including retry or cancellation charges already incurred upstream. Use the DeepSeek dashboard for billing.
- **Worker unavailable** — check the installed runtime and start it from the dashboard. A stopped or sleeping PC cannot serve the agent.
- **Official phone app** — OpenAI's current guide requires desktop-host setup for the consumer mobile connection. This preview offers no pairing route, and its DeepSeek process has no ChatGPT credentials. [OpenAI Remote connections](https://learn.chatgpt.com/docs/remote-connections)

My Agent is also available as an optional app in One Workspace Preview 159. Open **Updates → Check for updates**. If Workspace offers a new installer, choose **Back up and reinstall Workspace**, then check for updates again. Select **My Agent** and choose **Back up and install selected updates**. The managed app uses your One Workspace MyAccounts sign-in. [One Workspace Preview 159](https://github.com/oneworkspacestudio/one-workspace/releases/tag/v0.3.0-preview.159)

## Build and review

Run `./build.ps1 -Version 0.1.0-preview.2` with Go 1.27.5 on Windows. Node, Python, WSL and Docker are unnecessary on the target PC. Run `go test ./...` and `go vet ./...`. To exercise the real native app-server against the synthetic provider, set `MYAGENT_TEST_CODEX_PACKAGE` to the original pinned package archive before testing.

[Design decision](docs/adr-001.md) · [Security and permissions](docs/security.md) · [Management API](docs/management-api.md)
