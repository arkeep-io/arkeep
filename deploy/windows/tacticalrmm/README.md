# Arkeep agent on Windows with Tactical RMM

PowerShell scripts to install, update, detect and uninstall the Arkeep agent on
Windows machines managed by [Tactical RMM](https://docs.tacticalrmm.com/). They
let you roll out the agent to a fleet and update it remotely, without a login
on each machine.

| Script | What it does |
|---|---|
| [`Install-ArkeepAgent.ps1`](Install-ArkeepAgent.ps1) | Downloads and verifies the agent, writes its config, registers the scheduled task that runs it, starts it. Also repairs or reconfigures an existing install. |
| [`Update-ArkeepAgent.ps1`](Update-ArkeepAgent.ps1) | Replaces the agent binary with a newer release, waits for a running backup, rolls back if the new version does not start. Does nothing on a machine without Arkeep. |
| [`Detect-ArkeepAgent.ps1`](Detect-ArkeepAgent.ps1) | Prints `Arkeep <version>`, `Arkeep <version> (stopped)` or `No`, for a Tactical RMM custom field. Read-only. |
| [`Uninstall-ArkeepAgent.ps1`](Uninstall-ArkeepAgent.ps1) | Stops the agent, removes the scheduled task, the binary and, by default, the config, certificates and logs. |

The scripts also work outside Tactical RMM: run them from an elevated Windows
PowerShell prompt, or from any tool that runs scripts as `SYSTEM`.

Self-update of the agent binary is discussed in
[discussion #450](https://github.com/arkeep-io/arkeep/discussions/450). On
Linux, the agent packages update with the system
([ADR 0020](../../../docs/adr/0020-publish-the-agent-packages-in-an-apt-and-rpm-repository-on-cloudflare-r2.md)),
which leaves self-update of standalone binaries to a separate decision. Until
then, these scripts cover Windows fleets that already run Tactical RMM.

## How the agent runs on Windows

The agent is not a native Windows service. `Install-ArkeepAgent.ps1` runs it
from a scheduled task instead:

| Item | Location or value |
|---|---|
| Agent binary | `C:\Program Files\Arkeep\arkeep-agent.exe` |
| Config (environment variables, including the agent secret) | `C:\ProgramData\Arkeep\agent.env` |
| Launcher run by the task | `C:\ProgramData\Arkeep\run-agent.ps1` |
| State: certificates, extracted restic and rclone, restic cache | `C:\ProgramData\Arkeep\state` (`ARKEEP_STATE_DIR`) |
| Logs | `C:\ProgramData\Arkeep\logs\agent.log`, previous run in `agent.log.1` |
| Scheduled task | `Arkeep Agent`, runs as `SYSTEM` at boot and every 5 minutes |

- The task starts `run-agent.ps1`, which loads `agent.env` into the process
  environment and starts the agent. If the agent is already running, the
  launcher exits at once, so the 5-minute trigger acts as a watchdog that
  restarts a stopped agent.
- The task has no time limit and restarts on failure (every minute).
- `C:\ProgramData\Arkeep` is readable only by `SYSTEM` and `Administrators`:
  inheritance is removed on the folder, and its content inherits from it.
  Well-known SIDs are used, so the rights also apply on localized Windows.
- `agent.env` and `run-agent.ps1` are rewritten on every install. Settings
  already in `agent.env` are kept unless the script receives a new value,
  except `ARKEEP_STATE_DIR` and `ARKEEP_LOG_LEVEL`, which it always sets.
  Other agent variables added by hand (for example `ARKEEP_GRPC_TLS_CA`) are
  kept.

## Requirements

- Windows on x86-64 (`amd64`): the release publishes no other Windows build.
- Windows PowerShell 5.1 or later. The scripts are ASCII-only on purpose:
  Windows PowerShell 5.1 misreads UTF-8 files without a byte order mark.
- Outbound HTTPS to GitHub (`api.github.com` when the version is `latest`,
  `github.com` and its release download host).
- The agent must reach the server gRPC port (9090 by default) and, for the
  first enrollment, the server HTTP API. Behind a reverse proxy, port 9090
  needs TLS passthrough, see
  [Reverse proxy and TLS](https://arkeep.io/docs/installation/reverse-proxy-tls/).

## Set up Tactical RMM

1. In **Settings > Global Settings > Key Store**, add these keys:

   | Key | Example | Notes |
   |---|---|---|
   | `ARKEEP_SERVER_ADDR` | `arkeep.example.com:9090` | gRPC endpoint, `host:port`, no scheme |
   | `ARKEEP_SERVER_HTTP_ADDR` | `https://arkeep.example.com` | HTTP API used for enrollment; required behind a reverse proxy |
   | `ARKEEP_AGENT_VERSION` | `v0.13.2` | Version to deploy, or `latest` |
   | `ARKEEP_AGENT_SECRET` | | Same value as `ARKEEP_AGENT_SECRET` on the server |

   Pin `ARKEEP_AGENT_VERSION` to a release tag rather than `latest`: an
   update then happens when you change the key, not when a release is
   published.

2. In **Settings > Script Manager**, add each script with the **PowerShell**
   shell, run as `SYSTEM`:

   | Script | Script Arguments | Environment vars | Timeout |
   |---|---|---|---|
   | Install | `-ServerAddr {{global.ARKEEP_SERVER_ADDR}} -ServerHttpAddr {{global.ARKEEP_SERVER_HTTP_ADDR}} -Version {{global.ARKEEP_AGENT_VERSION}}` | `ARKEEP_AGENT_SECRET={{global.ARKEEP_AGENT_SECRET}}` | 900 s |
   | Update | `-Version {{global.ARKEEP_AGENT_VERSION}}` | | 900 s |
   | Detect | | | 60 s |
   | Uninstall | | | 900 s |

   Pass the secret through **Environment vars**, not through the arguments:
   arguments are shown in the script run history.

3. In **Settings > Global Settings > Custom Fields**, add an **Agent** field
   named `Arkeep`, of type **Text**.

4. In **Settings > Automation Manager**, add a task to a policy that applies
   to your Windows workstations and servers: script **Detect**, marked as a
   **collector task** that writes to the `Arkeep` custom field, run daily for
   example. Tactical RMM stores the last line of the script output in the
   field.

Tactical RMM has no agent tags at the time of writing. The `Arkeep` custom
field plays that role: it shows which machines run the agent, which version,
and whether it is stopped, and the dashboard search finds agents by its value.
To fill it at once instead of waiting for the collector task, run **Detect**
with **Tools > Bulk Script** and **Save results to Custom Field**.

## Install

- One machine: **Run Script** on the agent, script **Install**.
- Several machines: **Tools > Bulk Script**, script **Install**, targeting a
  client, a site, selected agents or all agents.

On a first install, the agent enrolls with the agent secret and appears in the
Arkeep console. Check it there, then assign it to policies.

Run **Install** again to change the server address, the HTTP address or the
secret: new values replace the ones in `agent.env`, the others are kept. When
nothing changed and the agent is up to date and running, the script does
nothing.

## Update remotely

1. Change `ARKEEP_AGENT_VERSION` in the Key Store, for example to the next
   release tag.
2. Run **Update** with **Tools > Bulk Script**. Machines without Arkeep exit
   at once with code 0, so targeting a whole client, site or all agents is
   safe. To target only the machines that run Arkeep, search the dashboard
   for the `Arkeep` custom field and select those agents.
3. Run **Detect** again, or wait for the collector task, to see the new
   version in the `Arkeep` field.

`Update-ArkeepAgent.ps1` does not change the config. Before it replaces the
binary, it waits up to `-MaxWaitMinutes` (10 by default) for a running backup,
detected as a `restic` or `rclone` process started from the agent state
folder. If the backup is still running, it exits with code 2 and you run it
again later. `-Force` interrupts the backup instead.

If the new version does not start within 20 seconds, or stops within the next
10 seconds, the script puts back the previous binary (`arkeep-agent.exe.old`), restarts it and exits with
code 3. The end of `agent.log` is in the script output.

## Uninstall

Run **Uninstall** on the machine, or with **Tools > Bulk Script**. It waits for
a running backup like the update, stops the agent and its child processes,
removes the scheduled task, `C:\Program Files\Arkeep` and
`C:\ProgramData\Arkeep`, then checks that nothing is left.

- `-KeepData` keeps `C:\ProgramData\Arkeep` (config, secret, certificates,
  logs), so a later install reuses the same agent identity.
- Backups already sent to destinations are not touched.
- The agent stays in the Arkeep console: delete it there.

`Install-ArkeepAgent.ps1 -Uninstall` also removes the agent but keeps the data
folder unless `-Purge` is added. It does not wait for a running backup.

## Exit codes

| Code | Install | Update | Uninstall |
|---|---|---|---|
| 0 | Installed, updated or already up to date | Updated, already up to date, or Arkeep not installed | Uninstalled, or not installed |
| 1 | Error | Error | Error, something is left behind |
| 2 | Update deferred: a backup is running | Update deferred: a backup is still running | Uninstall deferred: a backup is still running |
| 3 | | New version failed, previous version back in service | |

`Detect-ArkeepAgent.ps1` always exits with 0. Tactical RMM shows any other
code as a failed run.

## Security notes

- The scripts run as `SYSTEM`, and so does the agent. It can read every file
  on the machine, which a backup agent needs, and it runs the commands of
  policy hooks (see the
  [security model](https://arkeep.io/docs/concepts/security/)).
- The agent secret lives in the Tactical RMM Key Store and reaches the
  machine through an environment variable of the script run. On the machine,
  it is stored in `agent.env`, readable only by `SYSTEM` and
  `Administrators`. `Uninstall-ArkeepAgent.ps1` deletes it unless
  `-KeepData` is set.
- The download is checked against the SHA-256 in `checksums.txt` of the same
  release. This catches a corrupted or truncated download. It does not prove
  who built the release, since both files come from the same place. The
  release artifacts carry build provenance attestations
  ([ADR 0017](../../../docs/adr/0017-keep-registry-secrets-in-the-release-environment-and-attest-every-artifact.md))
  that the scripts do not verify, because `gh` is not on the managed
  machines. You can verify a release yourself with
  `gh attestation verify` before you set it in `ARKEEP_AGENT_VERSION`.
- The scheduled task runs `powershell.exe -ExecutionPolicy Bypass` on
  `run-agent.ps1`, which only `SYSTEM` and `Administrators` can modify.

## Known limits

- **Mapped drives:** `SYSTEM` does not see the drive letters mapped in a
  user session. Use UNC paths (`\\nas.example.lan\backups`) for sources and
  local destinations, with credentials stored for the `SYSTEM` account if the
  share needs them, or use an SFTP, S3 or Rclone destination.
- **Restart delay:** if the agent stops, the watchdog restarts it within
  5 minutes.
- **First start:** antivirus software can scan the agent binary for a while
  on first run. The install script waits up to 60 seconds for the agent to
  start.
- **Backup detection** relies on the `restic` and `rclone` processes under
  the agent state folder. A backup that runs no such process at that moment
  is not detected.
- **amd64 only**, as the published Windows build.
