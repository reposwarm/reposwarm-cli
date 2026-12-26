# reposwarm-cli

CLI for [RepoSwarm](https://github.com/reposwarm/reposwarm) — AI-powered multi-repo architecture discovery.

Written in Go. Single ~11MB binary, zero runtime dependencies, 4ms startup.

## Install

```bash
curl -fsSL https://raw.githubusercontent.com/reposwarm/reposwarm-cli/main/install.sh | sh
```

The installer and `reposwarm upgrade` check the binary against the release's
`SHA256SUMS` file and refuse to install on a mismatch. Pin a release with
`curl -fsSL .../install.sh | REPOSWARM_VERSION=<version> sh`; releases before v1.3.192 have no `SHA256SUMS` and
install only with `REPOSWARM_ALLOW_UNVERIFIED=1` (unchecked).

Or build from source (needs Go 1.27 or newer; `go.mod` names the version):
```bash
git clone https://github.com/reposwarm/reposwarm-cli.git
cd reposwarm-cli
go build -o reposwarm ./cmd/reposwarm
```

---

## 🤖 Agent-Native

Every command supports `--for-agent` for machine-friendly output. No spinners, no colors, no interactive prompts — just clean text that AI agents can parse.

```bash
# Agent gets JSON output
reposwarm status --for-agent --json

# Full local setup — zero human interaction needed
reposwarm new --local --for-agent

# Configure provider non-interactively
reposwarm config provider setup --provider bedrock --auth-method iam-role --region us-east-1 --non-interactive

# Debug logs (truncated at 5000 chars, with path to full file)
reposwarm debug-logs --for-agent

# Investigate and get results
reposwarm investigate https://github.com/org/repo --for-agent
reposwarm results read my-repo --for-agent
```

Designed for [OpenClaw](https://openclaw.ai), Claude Code, Codex, and any AI coding agent.

---

## Prerequisites

For **local setup** (`reposwarm new --local`):

| Tool | Version | Notes |
|------|---------|-------|
| Docker | 24+ | **Must be running** (not just installed) |
| Docker Compose | v2 | Usually bundled with Docker Desktop |
| Git | 2.x | For cloning repos |

> ⚠️ **Docker must be running.** The CLI checks this during setup and will warn you if Docker is installed but the daemon isn't started.
>
> No Node.js or Python needed — all services run as pre-built Docker containers.
>
> **Ports 3000, 3001, 5432, 7233, 8000 and 8233 must be free.** If another program listens on one, `new --local` names the port and the program, stops and changes nothing. It never ends a program of yours. Use `reposwarm stop` for an old install from source, or `reposwarm config set apiPort <port>` / `uiPort` for another API or web UI port.

For **remote setup** (connecting to an existing server): just the CLI binary. No other dependencies.

---

## Cookbook

Real workflows, copy-paste ready. Each recipe is a complete flow.

### 🚀 First Time Setup (Local)

```bash
reposwarm new --local             # Bootstrap everything: Temporal, API, Worker, UI
reposwarm status                  # Verify connection
reposwarm doctor                  # Full health check
reposwarm show ui                 # Open the web UI
```

Without a terminal (a script, CI), `new --local` starts the stack and skips the provider and git questions, so a saved provider stays. Afterwards, set a provider with `reposwarm config provider setup --provider ...`, or give the new worker the saved one with `reposwarm config provider set <provider>`. For git, use `reposwarm config worker-env set ...`. Then run `reposwarm restart worker`.

Run it again while RepoSwarm runs and it asks whether to replace the install; `--force` replaces it without asking. Replacing deletes the containers and their data (Temporal history, database tables). It deletes no file: `config.json`, the results in `~/.reposwarm/arch-hub` and everything else in the folder stay, and the old `worker.env` is kept as `temporal/worker.env.bak.<time>`. When the old one names a hub, the new `worker.env` starts with its hub and git settings; give it the provider again with `reposwarm config provider set <provider>`.

Every `new --local` writes `temporal/docker-compose.yml` and `temporal/.env` again, so your edits in `docker-compose.yml` are lost; a `.env` with lines of yours is kept as `.env.bak.<time>`. What stays is where your results go (the folder or git repo of the hub, `DYNAMODB_TABLE`) and the region in `temporal/.env`; change the hub with `--arch-hub-url` (with `--for-agent` or `--json`) or `reposwarm config arch-hub`, and the region with `reposwarm config worker-env set AWS_REGION <region>`. If the folder has a compose file or `.env` in `temporal/` that RepoSwarm did not make, or the containers were started from another folder, it stops and changes nothing. So it does when it cannot tell where your results go, for example because of a variable in that line; the message says what to run.

**Results missing from your hub folder?** In earlier releases a second `new --local` could take the folder away from the worker, and newer results went to the Docker volume `reposwarm_config-data`, which `uninstall` and a replace delete. Give the folder back with `reposwarm config arch-hub local ~/.reposwarm/arch-hub` (or your own folder). Nothing is moved or deleted. The same command mends a `docker-compose.yml` in which an earlier release cut the `~/.aws` mount in two (`stop` then fails with `mapping values are not allowed`). To see the results in the volume, and to copy those that the folder does not have:

```bash
docker run --rm -v reposwarm_config-data:/old:ro --entrypoint ls ghcr.io/reposwarm/worker:latest -l /old/arch-hub
docker run --rm -v reposwarm_config-data:/old:ro -v ~/.reposwarm/arch-hub:/new --entrypoint cp ghcr.io/reposwarm/worker:latest -rn /old/arch-hub/. /new/
```

### 🚀 First Time Setup (Remote Server)

```bash
reposwarm config init             # Interactive setup (enter API URL + token)
reposwarm status                  # Verify connection
```

---

### 🔍 Run Your First Investigation

```bash
reposwarm repos add my-app --url https://github.com/org/my-app
reposwarm investigate my-app      # Pre-flight checks run automatically
reposwarm wf progress             # Watch it work
reposwarm results sections my-app # Browse the results
reposwarm results read my-app     # Read the full report
```

### 🔍 Investigate All Repos

```bash
reposwarm investigate --all       # --parallel <n> is accepted and has no effect yet
reposwarm dashboard               # Live TUI — progress for every repo
```

### 🔍 Check Before You Start (Dry Run)

```bash
reposwarm preflight my-app        # System + repo readiness check
reposwarm investigate my-app --dry-run  # Pre-flight only, no workflow created
```

---

### 🩺 Something's Stuck — Full Diagnosis

The 2-minute flow that finds any issue:

```bash
# Step 1: What's wrong?
reposwarm doctor

# Step 2: Full install log (paged for humans, text dump for agents)
reposwarm debug-logs

# Step 3: Check for stalled workflows + worker errors
reposwarm errors

# Step 3: Zoom in on a specific workflow
reposwarm wf status <workflow-id> -v

# Step 4: See the Temporal event timeline
reposwarm wf history <workflow-id>

# Step 5: Check worker logs directly
reposwarm logs worker -f
```

**What `doctor` catches:**
- Missing env vars — driven by `providers.json` (single source of truth for LLM + git provider requirements)
- Git provider auth: GITHUB_TOKEN, GITLAB_TOKEN, AZURE_DEVOPS_PAT, etc. (based on configured git provider)
- Worker log runtime errors (crashes, tracebacks — env validation noise filtered out)
- Per-worker health in multi-worker setups
- Stalled workflows with zero progress
- Config, API, Temporal, DynamoDB connectivity
- Version compatibility (API ↔ CLI)
- CLI update availability (checks GitHub releases)

**What `errors` catches:**
- Activity failures, timeouts, workflow failures
- Stalled activities (scheduled but never started — worker can't pick them up)
- Zero-progress workflows (running > 30 min with nothing completed)
- Worker startup/validation failures

---

### 🔧 Fix Missing Environment Variables

When `doctor` tells you env vars are missing on a local install:

```bash
# See what's set and what's missing
reposwarm config worker-env list

# Set the missing vars
reposwarm config worker-env set ANTHROPIC_API_KEY sk-ant-your-key-here
reposwarm config worker-env set GITHUB_TOKEN ghp_your-token-here

# Restart the worker to pick up changes
reposwarm restart worker --wait

# Verify it's healthy now
reposwarm doctor
```

This recipe, and the fix loop under "Fix a Stuck Investigation" below, are for a
local install, where the worker reads `worker.env`. With a remote worker (ECS,
EKS) the API cannot read the worker's settings: `doctor` and `preflight` judge
the worker from the API's `/health`, report `Worker env` as `not checked: remote
worker`, and do not advise `config worker-env set`. Set its variables where the
worker is deployed.

### 🔧 Configure LLM Provider

RepoSwarm supports three provider backends:

| Provider | Auth | Best for |
|----------|------|----------|
| `anthropic` | API key | Direct Anthropic API access |
| `bedrock` | AWS credentials (IAM role, access keys, SSO, profile, or Bedrock API keys) | AWS-native environments |
| `litellm` | Proxy URL + optional key | **OpenAI, Gemini, Mistral, and 100+ other models** via [LiteLLM](https://github.com/BerriAI/litellm) proxy |

> **OpenAI and Gemini** are not built-in providers — use `litellm` to route to them. See the [LiteLLM section](#using-openai-gemini-or-other-models-via-litellm) below.

#### Anthropic (Direct API)

```bash
# Interactive (needs a terminal)
reposwarm config provider setup

# Non-interactive
reposwarm config provider setup \
  --provider anthropic \
  --api-key sk-ant-api03-YOUR-KEY \
  --model sonnet \
  --non-interactive
```

#### Amazon Bedrock

```bash
# IAM role (EC2 instance profile / ECS task role — recommended)
reposwarm config provider setup \
  --provider bedrock \
  --auth-method iam-role \
  --region us-east-1 \
  --model opus \
  --non-interactive

# AWS access keys
reposwarm config provider setup \
  --provider bedrock \
  --auth-method access-keys \
  --aws-key AKIA... \
  --aws-secret wJalr... \
  --region us-east-1 \
  --model sonnet \
  --non-interactive

# AWS SSO / Identity Center
reposwarm config provider setup \
  --provider bedrock \
  --auth-method sso \
  --aws-profile my-sso-profile \
  --region us-west-2 \
  --model sonnet \
  --non-interactive

# Named AWS profile (~/.aws/credentials)
reposwarm config provider setup \
  --provider bedrock \
  --auth-method profile \
  --aws-profile prod \
  --region us-east-1 \
  --model opus \
  --non-interactive

# Bedrock API keys (from AWS Console → Bedrock → API keys)
reposwarm config provider setup \
  --provider bedrock \
  --auth-method api-keys \
  --bedrock-key br-... \
  --region us-east-1 \
  --model sonnet \
  --non-interactive
```

> **Changing the auth method:** when you name another auth method, or give a credential with it, the AWS credentials of the other methods are removed from the worker, and the output names them. They stay when the new method has no credential yet (a profile, a key pair or a Bedrock API key), when a Docker worker cannot see `~/.aws` for a profile, and when a new value could not be written. With a Bedrock API key they also stay without Docker or when you use CodeCommit, because DynamoDB and CodeCommit need them; the output then says what to do. Enter at the wizard's question changes no credential. An `AWS_PROFILE` that the worker already has stays unless you name another with `--aws-profile` or in the wizard, and the CLI config takes over its name. New access keys also remove an old `AWS_SESSION_TOKEN`. For temporary keys in a Docker install, set theirs afterwards: `reposwarm config worker-env set AWS_SESSION_TOKEN <token>`, then `reposwarm restart worker`. Without Docker the API does not take a session token.

> **How IAM role auth works in Docker:** The worker container runs with `network_mode: host`, sharing the host's network stack. This lets the AWS SDK inside the container reach EC2 instance metadata (IMDSv2) and so use the instance role, much like a task role in ECS Fargate. No credential injection or special configuration needed. Host networking does not bring in the host's `~/.aws`: that folder reaches the worker only through a read-only mount, made only when the worker's identity needs it and never with `mountAwsDir off` (see [Remote Access via SSH Tunnel](#-remote-access-via-ssh-tunnel)).

#### Using OpenAI, Gemini, or Other Models via LiteLLM

RepoSwarm uses Claude under the hood, so non-Anthropic models require a [LiteLLM](https://github.com/BerriAI/litellm) proxy to translate between APIs. LiteLLM supports 100+ models including OpenAI, Gemini, Mistral, Cohere, and more.

**1. Start a LiteLLM proxy** (one-time setup):

```bash
pip install litellm

# OpenAI
litellm --model openai/gpt-4o --port 4000

# Google Gemini
GEMINI_API_KEY=your-key litellm --model gemini/gemini-2.5-pro --port 4000

# Or use a config file for multiple models:
# See https://docs.litellm.ai/docs/proxy/configs
litellm --config litellm_config.yaml --port 4000
```

**2. Point RepoSwarm at the proxy:**

```bash
# OpenAI via LiteLLM
reposwarm config provider setup \
  --provider litellm \
  --proxy-url http://localhost:4000 \
  --proxy-key sk-your-litellm-key \
  --model openai/gpt-4o \
  --non-interactive

# Google Gemini via LiteLLM
reposwarm config provider setup \
  --provider litellm \
  --proxy-url http://localhost:4000 \
  --model gemini/gemini-2.5-pro \
  --non-interactive

# Any other LiteLLM-supported model
reposwarm config provider setup \
  --provider litellm \
  --proxy-url https://my-proxy.example.com \
  --proxy-key sk-proxy-key \
  --model mistral/mistral-large-latest \
  --non-interactive
```

> **Note:** Investigation quality may vary with non-Claude models. RepoSwarm's prompts and workflows are optimized for Claude Sonnet/Opus.

#### Provider Management

```bash
# Quick-switch provider (a change of provider drops the model pins, the same provider only those it cannot use)
reposwarm config provider set bedrock
reposwarm config provider set anthropic --check

# Check what's configured (detects CLI vs worker drift)
reposwarm config provider show

# List available model aliases
reposwarm config model list

# Pin model versions (prevents silent version drift)
reposwarm config model pin

# Restart worker to apply changes
reposwarm restart worker
```

> **Setting up again:** what you do not give to a second `config provider setup` stays as it is saved: key, proxy URL, region, auth method, model and pins (`--pin=false` drops the pins). In the wizard Enter keeps the saved answer, and Ctrl-D stops and changes nothing. A saved model that the provider does not have gives way to `sonnet`, and the output says so. A proxy key stays with its URL: with another `--proxy-url` the saved key is dropped, and the one in the worker too, so give `--proxy-key` as well; `--proxy-key ""` means no key. A key or proxy URL that you set with `config worker-env set` stays in the worker, and the output says so when it is not the saved one. So with your own gateway under provider `anthropic` (its URL in `ANTHROPIC_BASE_URL`) you can change only the model: URL and key stay. In a Docker install a new `--api-key` replaces such a pair and goes to Anthropic; for a new key of the gateway use `config worker-env set ANTHROPIC_API_KEY`. An `ANTHROPIC_API_KEY` in the shell is used only when no Anthropic key is saved, and then it also replaces one in the worker, but not one next to your own gateway's URL; to replace a saved one use `--api-key`. When the shell has a gateway in `ANTHROPIC_BASE_URL` too, its key is that gateway's and is not used.

> **Keys and a switch:** in a Docker install the worker holds the keys of one provider at a time. A switch removes the others from `worker.env` and names them; a proxy URL and key set by hand stay when you switch to LiteLLM with no proxy URL saved. An Anthropic key, a LiteLLM key or URL and an AWS profile given to `config provider setup` stay in the CLI config and come back when you switch back with `config provider set` (the profile while the auth method is still `profile` or `sso`). AWS access keys, a Bedrock API key and any key set with `config worker-env set` do not: set them again after you switch back, with `reposwarm config worker-env set <KEY> <value>`. The key saved as `proxyKey` is never used as the Anthropic key, also when it is in the shell as `ANTHROPIC_API_KEY`: with no other key, a switch to Anthropic leaves none. Whenever a switch to Anthropic leaves the worker with no key, the output says so and how to set one. When the worker holds another key next to a proxy URL and there is no Anthropic key to send, or it is the saved Anthropic key itself, the CLI cannot tell whose it is: key and URL both stay, and the output says how to finish. Without Docker the API hides the keys, so the CLI compares the first and last four letters that it shows. A key or proxy URL that matches a saved one makes room for the new provider's, and the output names it. One that does not match stays, and nothing is sent that could go to the wrong company or proxy: no Anthropic key while the worker has another URL in `ANTHROPIC_BASE_URL`, no proxy URL while it has another key and the proxy has none, no saved proxy key while the worker uses it with another URL than the saved one, and neither of the two when the CLI cannot read the worker's settings. The output then says so and prints the commands that finish the switch. `config provider set` and a key that you give replace another key too, and name it. The old provider's other settings, such as those of Bedrock, stay: the output names them, with the commands that remove them (not while LiteLLM has no URL: a key there would then go to Anthropic). A worker that the API starts may keep using the old provider until you run those; one that `start` or `restart` of the CLI starts on an old install from source uses the provider in the config.

### 🔧 Configure Git Provider

Tell RepoSwarm which git hosting platform your repos are on, so it knows what credentials to require:

```bash
# Interactive setup
reposwarm config git setup

# Direct set
reposwarm config git set github        # GitHub (needs GITHUB_TOKEN)
reposwarm config git set codecommit    # AWS CodeCommit (needs IAM + AWS CLI)
reposwarm config git set gitlab        # GitLab (needs GITLAB_TOKEN)
reposwarm config git set azure         # Azure DevOps (needs AZURE_DEVOPS_PAT + ORG)
reposwarm config git set bitbucket     # Bitbucket (needs USERNAME + APP_PASSWORD)

# Show current config + required env vars
reposwarm config git show
```

After setting the git provider, `doctor` will check for the correct authentication variables:

```bash
reposwarm doctor
# Worker Environment
#   ✗ GITHUB_TOKEN — NOT SET — GitHub personal access token
#      Set it: reposwarm config worker-env set GITHUB_TOKEN <value>
```

### 📋 View Changelog

```bash
reposwarm changelog                    # Current version's release notes
reposwarm changelog v1.3.50            # Specific version
reposwarm changelog latest             # Latest release
reposwarm changelog --all              # All releases with dates
reposwarm changelog --since v1.3.45    # Cumulative changes since a version
```

### ⬆️ Upgrade Components

```bash
reposwarm upgrade                      # Local install: upgrade everything. Otherwise: the CLI only
reposwarm upgrade cli                  # Upgrade the CLI binary from GitHub releases
reposwarm upgrade api                  # Pull the latest API image and recreate its container
reposwarm upgrade ui                   # Same for the UI
reposwarm upgrade worker               # Same for the worker
reposwarm upgrade all                  # Upgrade the CLI and all Docker services
```

### 🌐 Remote Access via SSH Tunnel

When RepoSwarm runs on a remote server (EC2, VPS), access the web UI through an SSH tunnel:

```bash
reposwarm tunnel                       # Shows copy-paste SSH tunnel command
```

The local stack listens on `127.0.0.1` only, so the tunnel is the way in from another machine. You can publish the API and web page on every interface instead, with no tunnel. **Anyone who can reach the host can then use the web page, and through it control the whole stack, with no login**: the web page passes the API token on for every caller. Do this only behind a firewall you trust.

```bash
reposwarm config set bindAddress 0.0.0.0
reposwarm upgrade all                  # updates docker-compose.yml (with a backup) and recreates the containers
```

AWS credentials for the worker come from `worker.env` (`reposwarm config provider setup`), from `~/.aws`, or from an instance role. The API container reads `worker.env` only, so it works with a key pair there but not with `AWS_PROFILE` alone (it has no `~/.aws`).

`~/.aws` is mounted read-only into the worker only when its identity needs it: `worker.env` names `AWS_PROFILE`, or names neither a key pair nor a Bedrock API key while `~/.aws` has a credential source (a key, `credential_process`, SSO, a role or a web identity token; a `config` with only a region is not one). **The worker can then read every profile and cached SSO token in `~/.aws`**, and it runs an AI agent over repository content. To never mount it: `reposwarm config set mountAwsDir off` and `reposwarm upgrade all`. Any value other than `auto` or `off` (in any case) stops setup and upgrade with an error, so a typo never mounts it. On Linux the worker runs as uid 1000; files owned by another user with mode 0600 cannot be read.

No made-up AWS key is written to any file. At each start the worker asks its own AWS SDK (boto3) whether any credentials resolve. Only when none do and no AWS key is set does it set a plainly named dummy key (`DUMMYFORDYNAMODBLOCALONLY`), so it can still write to DynamoDB Local. With Bedrock selected it sets the dummy only for a Bedrock API key (`AWS_BEARER_TOKEN_BEDROCK`): Bedrock calls then use the API key and the dummy is used for DynamoDB Local only. The check runs only at start: if credentials appear later (for example after `aws sso login`), restart the worker with `reposwarm restart worker`.

`reposwarm upgrade` updates a `docker-compose.yml` from an older release in place and backs up each file it changes first (`*.bak.<time>`). If it cannot secure the file (an unusual layout, a port it cannot bind, a worker with its own `command:`, `entrypoint:` or `<<` merge key, `extends:`, `include:`, a second YAML document, another compose file next to it such as `compose.yaml` or `docker-compose.override.yml`, `COMPOSE_FILE` set, a port or `network_mode` whose variables would move it to another address, a symbolic link, or a read-only file), it changes nothing, stops with a non-zero exit and says why. It prints `updated` only when the file changed, and a second run changes nothing.

**The worker gets 120 seconds to stop.** Docker's own limit is 10. New and upgraded files have `stop_grace_period: 120s` for the worker: it ends the steps it has or gives them back, so a run goes on soon. A step that is cut off can wait 15 minutes before it is tried again. `stop`, `restart`, `upgrade`, `uninstall` and a second `new --local` can take that long while the worker has work, and say so; an idle worker stops at once. A `stop_grace_period` of your own stays.

**DynamoDB Local's tables (your local results) move onto its volume.** Older compose files ran DynamoDB Local with `-sharedDb` only, so its tables lived inside the container (`/home/dynamodblocal/shared-local-instance.db`) and the `dynamodb-data` volume stayed empty; recreating the container dropped them. New and upgraded files add `-dbPath /home/dynamodblocal/data` (the volume) and `user: root`, because the volume's mount point is owned by root and the image's own user cannot write there. DynamoDB Local then runs as root inside its own container, which has only that volume and a port on 127.0.0.1. On upgrade from an old file, before anything is changed, `reposwarm upgrade` stops the old container, copies its database out to `temporal/.dynamodb-carry-<random>/` (kept as a backup), copies it into the volume with a one-off helper container from the same image, checks the copy (sha256) and only then writes the new file and recreates DynamoDB Local on the volume. A database already in the volume is never overwritten. If the old container is missing, its database was not closed cleanly, or the copy cannot be checked, it stops, changes nothing, starts the old container again if it was running and says so. To go on anyway and lose the old tables: `reposwarm upgrade all --discard-local-db`. A second upgrade does nothing. If an upgrade was cut off after writing the file but before recreating DynamoDB Local, the next `upgrade`, `restart` or `start temporal` sees the old container and carries its tables first (or refuses if the volume already holds different data). After a good carry only the newest `temporal/.dynamodb-carry-*` copy is kept; delete it once DynamoDB Local works. Two upgrades of one install cannot run at once, and `reposwarm restart` / `start` do not run during one: they stop at once with a non-zero exit (lock `temporal/.upgrade.lock`). After an interrupted upgrade, run `reposwarm upgrade all` first; do not `docker compose start` or `docker compose up -d` the old stack by hand, or rows written in between can be lost.

### 🗑️ Uninstall

```bash
reposwarm uninstall                    # Interactive removal
reposwarm uninstall --force            # Skip confirmation
reposwarm uninstall --keep-config      # Keep config.json and the .env files with keys
reposwarm uninstall --json             # Only list what it would remove and keep
```

For local installs: stops the services, removes the Docker containers with their data (`docker compose down -v`), and removes the files RepoSwarm made.
For remote CLI-only setups: removes the binary and config, warns about the server.

It lists what it removes and what it keeps before it acts. It keeps, also with `--force`:

- **Every file RepoSwarm did not make.** A folder is removed only when it is empty afterwards, so `--dir ~/projects` never costs you `~/projects`. Links, and the files behind them, stay too.
- **Your results** in `~/.reposwarm/arch-hub`. Delete that folder yourself when you no longer need it.
- **An `api`, `worker` or `ui` folder of an old install from source** when it holds a file, change, commit, tag or stash of yours, results in `temp/`, or a running program, or when `git` cannot tell. The reason is printed.
- **`temporal/` and all data** when you added a service, a volume or another section (such as `include` or `networks`) to its `docker-compose.yml`. Only RepoSwarm's containers are removed then. Other edits in that file go with it.
- **A process it cannot tell to be RepoSwarm's.** It prints the process and the command to stop it. Processes of an old install from source are stopped only when the `.pid` file, the folder and the start time all match.

### 🔧 Fix a Stuck Investigation (End-to-End)

The full fix loop on a local install — from broken to running in 6 commands:

```bash
reposwarm doctor                  # → finds: ANTHROPIC_API_KEY NOT SET
reposwarm config worker-env set ANTHROPIC_API_KEY sk-ant-xxx
reposwarm config worker-env set GITHUB_TOKEN ghp_xxx
reposwarm restart worker --wait   # → ✅ worker-1 healthy
reposwarm wf retry <workflow-id>  # → terminates old, starts new
reposwarm wf progress             # → watch it go
```

### 🔧 Replace a Stuck Investigation

```bash
# Terminates any existing workflow for this repo, then starts fresh
reposwarm investigate my-app --replace
```

### 🔧 Retry a Failed Investigation with a Different Model

```bash
reposwarm wf retry <workflow-id> --model claude-opus-5-5
```

---

### 📊 Monitor Running Investigations

```bash
# Live dashboard (htop-style, all repos)
reposwarm dashboard

# Focus on one repo
reposwarm dashboard --repo my-app

# Watch a specific workflow with step checklist
reposwarm wf progress --repo my-app --wait

# Quick snapshot for scripts/agents
reposwarm dashboard --json
reposwarm errors --json
```

### 📊 Check Worker Health

```bash
# List all workers
reposwarm workers list

# Deep-dive on a specific worker
reposwarm workers show worker-1

# See all services (Docker containers or processes)
reposwarm services
```

---

### 🔎 Search and Explore Results

```bash
# Search across all investigations
reposwarm results search "authentication" --max 10

# Read a specific section
reposwarm results read my-app authentication

# Compare two repos
reposwarm results diff repo-a repo-b

# Export everything to markdown files
reposwarm results export --all -d ./docs

# Audit completeness (all 17 sections present?)
reposwarm results audit
```

---

### 📖 Query Architecture Results — `ask` CLI

Architecture querying has moved to the standalone [`ask`](https://github.com/reposwarm/ask-cli) CLI.

**RepoSwarm writes** architecture docs (investigations). **`ask` reads** them.

```bash
# Install ask
curl -fsSL https://raw.githubusercontent.com/reposwarm/ask-cli/main/install.sh | sh

# Set up local askbox (auto-detects RepoSwarm config)
ask setup

# Query your architecture
ask "how does auth work across services?"
ask results list
ask results search "DynamoDB"
ask results export --all -d ./docs
```

See the [ask README](https://github.com/reposwarm/ask-cli) for full documentation.

> **Note:** `reposwarm ask --arch` and `reposwarm results` still work but will show a deprecation notice pointing to the `ask` CLI.

---

### 🧹 Cleanup and Maintenance

```bash
# Terminate runs still open after 24h (preview first)
reposwarm wf prune --status running --older 24h --dry-run
reposwarm wf prune --status running --older 24h -y

# Closed runs (completed/failed/terminated) cannot be deleted through the API:
# prune lists them as kept; Temporal drops them after its retention period.
# Prune reads up to 20 pages of 100 runs and says so if there were more.
reposwarm wf prune --status failed --dry-run

# Gracefully cancel a running investigation (finishes current step)
reposwarm wf cancel <workflow-id>

# Hard terminate (immediate)
reposwarm wf terminate <workflow-id> -y
```

---

### ⚙️ Service Management (Local Mode)

```bash
# See what's running
reposwarm services

# Restart everything
reposwarm restart

# Restart just the worker
reposwarm restart worker --wait

# Stop/start individual services
reposwarm stop worker
reposwarm start worker --wait

# Check all service URLs
reposwarm url all
```

---

### 🤖 Agent / Script Integration

Every command supports `--json` for structured output and `--for-agent` for plain text:

`--json` prints one JSON document. Two commands stream instead:
`investigate --json --wait` (single repo or `--all`) and
`wf progress --repo <name> --json --wait`. They print
[JSON Lines](https://jsonlines.org/), one compact object per line, with an
`event` field (`step_complete`, `workflow_done`, `workflow_lost`; with
`investigate --all` also `start_failed` and a last `all_done`). In
`workflow_done`, `written` is the sections this run wrote, `kept` the ones an
earlier run wrote and this one reused, and `completed` is `written` + `kept`
when the run completed, else `written`. Warnings go to stderr.
`investigate --wait` follows the run by the workflow id the start returned (or,
on a 409, the running one the API names); `wf progress --repo <name> --wait`
follows the run it finds for that repo. Both exit 0 only when that run
completed: non-zero when it failed, was terminated or canceled, timed out, or
could not be read for about a minute. One case differs: when
`wf progress --repo <name> --json --wait` finds no run for the repo, it prints
one JSON document, `{"error": "no_workflow", "repo": "<name>"}` (no `event`
field), and exits 0.

A command that fails under `--json` prints one object on stdout,
`{"success": false, "error": "...", "status": 404}` (`status` only when the
API answered), prints nothing on stderr, and exits 1. If the command had
already printed its own JSON (a `--wait` stream, `ask`, `start`, a failed `status`,
a failed `changelog [version]`),
no second object is added and the error line goes to stderr as before.

A mistyped subcommand under any command group (`reposwarm config server-show`,
`reposwarm workflows lst`) is an error: it names the word and the group,
suggests a close subcommand, and exits 1 (one JSON object under `--json`).
A group with no word, and `--help` anywhere, still print help and exit 0.

```bash
# Check system health programmatically
reposwarm doctor --json | jq '.checks[] | select(.status=="fail")'

# Get all errors as JSON
reposwarm errors --json | jq '.workerErrors, .stalls, .errors'

# Single dashboard snapshot (no TUI, exits immediately)
reposwarm dashboard --json

# Pre-flight check before scripted investigation
reposwarm preflight my-app --json | jq '.ready'

# Investigate with no prompts
reposwarm investigate my-app --force --json

# Start and follow that run to its end: JSON Lines, one object per line
# (step_complete ..., then workflow_done). Exit 0 only if the run completed.
reposwarm investigate my-app --force --json --wait | jq -c 'select(.event=="workflow_done")'

# Worker status for monitoring
reposwarm workers list --json | jq '.workers[] | {name, status, envStatus}'

# Service health for monitoring
reposwarm services --json | jq '.[] | {name, status, pid}'
```

---

## Command Reference

### Setup & Configuration

| Command | Description |
|---------|-------------|
| `reposwarm config init` | Ask for the API URL and token. Run again, Enter keeps the saved value and every other setting stays |
| `reposwarm config show` | Display config (includes server config + model drift warning) |
| `reposwarm config set <key> <value>` | Update a config value |
| `reposwarm config server` | View server-side config |
| `reposwarm config server-set <key> <value>` | Update server config |
| `reposwarm config worker-env list` | Show worker env vars (`--reveal` for unmasked values) |
| `reposwarm config worker-env set <K> <V>` | Set worker env var (`--restart` to auto-restart) |
| `reposwarm config worker-env unset <K>` | Remove worker env var |
| `reposwarm config provider setup` | Interactive provider setup (Anthropic, Bedrock, LiteLLM) |
| `reposwarm config provider set <provider>` | Quick-switch provider (`anthropic`, `bedrock`, `litellm`) |
| `reposwarm config provider show` | Show provider config + drift detection. It checks what the worker reads: `worker.env` in a Docker install, else the settings behind the API |
| `reposwarm config model set <alias\|id>` | Set model (resolves aliases per provider, `--sync` to worker, then `restart worker`) |
| `reposwarm config model show` | Show model across CLI, server, and worker |
| `reposwarm config model list` | List aliases with resolved IDs per provider |
| `reposwarm config model pin` | Pin all model aliases to current versions, in the config and, for Bedrock, in the worker (then `restart worker`). In a Docker install a model you chose goes to the worker too |
| `reposwarm config git setup` | Interactive git provider setup |
| `reposwarm config git set <provider>` | Set git provider (`github`, `codecommit`, `gitlab`, `azure`, `bitbucket`) |
| `reposwarm config git show` | Show git provider config |
| `reposwarm config arch-hub show` | Show where architecture hub output is stored |
| `reposwarm config arch-hub local <path>` | Store it in a local directory |
| `reposwarm config arch-hub github` | Store it in a GitHub repo (`--url`, `--repo`, `--token`) |
| `reposwarm new --local` | Bootstrap complete local installation (`--force` replaces a running one without asking) |
| `reposwarm upgrade` | Local install: same as `upgrade all`. Otherwise: the CLI only |
| `reposwarm upgrade cli` | Upgrade the CLI binary from GitHub releases (`--force` reinstalls it even when it is up to date) |
| `reposwarm upgrade api\|ui\|worker` | Local install: pull the latest image and recreate the container. Remote: changes nothing; prints the API's version and says the deployment pipeline manages the services |
| `reposwarm upgrade all` | CLI + all Docker services (`--force` reinstalls an up-to-date CLI and lets the image pull go on past an image that fails to pull; images are pulled with or without it; `--discard-local-db`) |
| `reposwarm teardown` | Stop and remove all local Docker containers (`--volumes` also deletes data, `--force`) |
| `reposwarm uninstall` | Remove RepoSwarm from this machine; keeps every file it did not make and your results (`--force`, `--keep-config`) |
| `reposwarm changelog [version]` | Release notes (`--all`, `--since`) |
| `reposwarm tunnel` | Show SSH tunnel instructions |
| `reposwarm show <target>` | Open in the browser: `temporal`, `ui`, `api`, `hub` |
| `reposwarm url <service>` | Print a URL: `temporal`, `temporal-grpc`, `ui`, `api`, `hub`, `all` |

### Diagnostics

| Command | Description |
|---------|-------------|
| `reposwarm status` | Quick API health + latency |
| `reposwarm doctor` | Full diagnosis: config, API, Temporal, workers, env, logs, stalls (`--fix` tries automatic fixes) |
| `reposwarm preflight [repo]` | Verify system readiness for an investigation |
| `reposwarm errors` | Errors + stalls + worker failures (`--repo`, `--stall-threshold`) |
| `reposwarm logs [service]` | View service logs (`-f` follow, `-n` lines) |
| `reposwarm debug-logs` | Show the latest install/setup log |

### Workers & Services

| Command | Description |
|---------|-------------|
| `reposwarm workers list` | All workers: health, queue, env status (`-v` for PID/host) |
| `reposwarm workers show <name>` | Worker deep-dive: env, logs, tasks |
| `reposwarm services` | Process table: PID, status, port, manager |
| `reposwarm restart [service]` | Restart one or all (`--wait`, `--timeout`). In a Docker install a container gets 30 seconds (`--timeout`) to be healthy, and up to 60 more while docker does not know its health yet; if it still does not know then, the command says so and exits 0. On an old install from source the worker gets up to 2 minutes to finish its work first, and is started with the settings in `worker/.env`. When the config names a provider, the config decides its key, URL, AWS login, region and models: `worker/.env` only adds a key with its URL, or an AWS login, that the config does not have, and never mixes two providers. What is not used is named. An Anthropic, proxy or Bedrock API key from the config or `worker/.env` is never sent to a gateway that only the shell names (`ANTHROPIC_BASE_URL`, or `ANTHROPIC_BEDROCK_BASE_URL` for Bedrock), unless the shell has the same key: the start is refused. Without the key it needs, the running worker is not stopped. Ctrl-C ends only the command: it says which services run |
| `reposwarm stop [service]` | Graceful stop of one service, or all when none is named. In a Docker install it stops the container. Exit code 1 when a service did not stop, 0 when it was not running. On an old install from source, the worker gets up to 2 minutes to finish its work, and a process that is not certainly RepoSwarm's is left running and named |
| `reposwarm start <service>` | Start service (`--wait` for health check). In a Docker install it starts the container, and docker's error names the port when it is taken. While docker does not know the health yet it waits up to 90 seconds, then says so and exits 0. On an old install from source the error also names the program |

### Repositories

| Command | Description |
|---------|-------------|
| `reposwarm repos list` | List repos (`--source`, `--filter`, `--enabled`) |
| `reposwarm repos show <name>` | Detailed repo view |
| `reposwarm repos add <name>` | Add repo (`--url`, `--source`) |
| `reposwarm repos remove <name>` | Remove (`-y` skip confirm) |
| `reposwarm repos enable/disable <name>` | Toggle investigation eligibility |
| `reposwarm repos discover` | Auto-discover repos from your configured git provider (GitHub, GitLab, CodeCommit, Azure DevOps, Bitbucket) |

### Investigation & Workflows

| Command | Description |
|---------|-------------|
| `reposwarm investigate <repo>` | Start investigation (pre-flight auto-runs); `--wait` follows that run by its id, exit 0 only if it completed |
| | `--force` skip pre-flight, `--replace` terminate existing, `--dry-run` |
| `reposwarm investigate --all` | All enabled repos (`--parallel` is accepted and has no effect yet) |
| `reposwarm wf list` | List recent workflows (`--limit`) |
| `reposwarm wf status <id>` | Workflow details (`-v` for activities + worker attribution) |
| `reposwarm wf history <id>` | Temporal event timeline (`--filter`, `--limit`) |
| `reposwarm wf progress` | Progress across repos (`--repo`, `--wait`) |
| `reposwarm wf watch [id]` | Live watch (`--interval`) |
| `reposwarm wf retry <id>` | Terminate + re-investigate (`-y`, `--model`) |
| `reposwarm wf cancel <id>` | Graceful cancel (current activity completes) |
| `reposwarm wf terminate <id>` | Hard stop (`-y`, `--reason`) |
| `reposwarm wf prune` | Terminate old open runs; closed runs are kept (`--older`, `--status`, `--dry-run`) |
| `reposwarm dashboard` | Live TUI (`--repo` focused, `--json` single snapshot) |

### Results & Analysis

| Command | Description |
|---------|-------------|
| `reposwarm results list` | Repos with results |
| `reposwarm results sections <repo>` | Section list |
| `reposwarm results read <repo> [section]` | Read results (`--raw` for markdown) |
| `reposwarm results meta <repo> [section]` | Metadata only, no content |
| `reposwarm results search <query>` | Full-text search (`--repo`, `--section`, `--max`) |
| `reposwarm results export <repo> -o file.md` | Export to file |
| `reposwarm results export --all -d ./docs` | Export all |
| `reposwarm results audit` | Validate completeness |
| `reposwarm results diff <repo1> <repo2>` | Compare investigations |
| `reposwarm results report [repos...] -o f.md` | Consolidated report |

### Architecture Queries (Askbox)

| Command | Description |
|---------|-------------|
| `reposwarm ask <question>` | Quick Q&A about RepoSwarm usage, answered by the API. With no API configured, a plain question (no `--json`, no `--for-agent`) is handed to the standalone `ask` CLI when one is installed |
| `reposwarm ask --arch <question>` | Architecture analysis via askbox agent |
| | `--repos` scope to repos, `--adapter` choose agent, `--no-wait` async |

### Prompts

| Command | Description |
|---------|-------------|
| `reposwarm prompts list` | List prompts |
| `reposwarm prompts show <name>` | View template (`--raw`) |
| `reposwarm prompts create/update/delete <name>` | Manage prompts |
| `reposwarm prompts toggle <name>` | Enable/disable |
| `reposwarm prompts order <name> <position>` | Set execution order (1 or more) |
| `reposwarm prompts context <name> <text>` | Set prompt context/instructions |
| `reposwarm prompts versions <name>` | List version history |
| `reposwarm prompts rollback <name> <version>` | Roll back to a version |
| `reposwarm prompts types` | List prompt types |
| `reposwarm prompts export` | Export all prompts as JSON (`-o` file) |
| `reposwarm prompts import <file>` | Import prompts from a JSON file |

A prompt name that starts with `type_` is refused: the API keeps prompt types
under those names. `prompts create` without `--order` stores order 999.

## Global Flags

| Flag | Description |
|------|-------------|
| `--json` | JSON output |
| `--for-agent` | Plain text (no colors/formatting) |
| `--api-url <url>` | Override API URL |
| `--api-token <token>` | Override API token |
| `--verbose` | Debug info |
| `-v` / `--version` | Print version |

## Environment Variables

| Variable | Description |
|----------|-------------|
| `REPOSWARM_API_URL` | Override API URL |
| `REPOSWARM_API_TOKEN` | Override bearer token |

### Provider Environment Variables

These are set automatically by `config provider setup` — you normally don't need to touch them:

| Variable | When | Description |
|----------|------|-------------|
| `CLAUDE_CODE_USE_BEDROCK` | Bedrock | Set to `1` to enable Bedrock mode |
| `AWS_REGION` | Bedrock | Required (Bedrock doesn't read `.aws/config`). In a Docker install the containers take it from `temporal/.env`. A region you name (`--region`, the wizard, or `config worker-env set AWS_REGION`) is written there too; a command without one leaves that file alone. An `AWS_REGION` in the shell that starts them wins. The API container gets a new region after `reposwarm restart api` |
| `ANTHROPIC_MODEL` | All | Primary model ID |
| `ANTHROPIC_SMALL_FAST_MODEL` | All | Fast/cheap model for triage |
| `ANTHROPIC_BASE_URL` | LiteLLM | Proxy endpoint URL |
| `ANTHROPIC_DEFAULT_OPUS_MODEL` | Bedrock | Pinned Opus version |
| `ANTHROPIC_DEFAULT_SONNET_MODEL` | Bedrock | Pinned Sonnet version |
| `ANTHROPIC_DEFAULT_HAIKU_MODEL` | Bedrock | Pinned Haiku version |

### Git Provider Environment Variables

Set via `config git set <provider>` — determines which credentials are required:

| Variable | Git Provider | Description |
|----------|-------------|-------------|
| `GITHUB_TOKEN` | GitHub | Personal access token (scopes: repo) |
| `GITLAB_TOKEN` | GitLab | Personal/project access token |
| `GITLAB_URL` | GitLab | Instance URL (optional, default: gitlab.com) |
| `AZURE_DEVOPS_PAT` | Azure DevOps | Personal access token |
| `AZURE_DEVOPS_ORG` | Azure DevOps | Organization name (for example `myorg`) |
| `BITBUCKET_USERNAME` | Bitbucket | Bitbucket username |
| `BITBUCKET_APP_PASSWORD` | Bitbucket | App password |
| `AWS_REGION` | CodeCommit | AWS region (uses IAM for auth) |

### Model Alias Resolution

| Alias | Anthropic API | Amazon Bedrock |
|-------|---------------|----------------|
| `sonnet` (default) | `claude-sonnet-5-5` | `us.anthropic.claude-sonnet-5-5` |
| `opus` | `claude-opus-5-5` | `us.anthropic.claude-opus-5-5` |
| `haiku` | `claude-haiku-5-5` | `us.anthropic.claude-haiku-5-5` |
| `fable` | `claude-fable-5-2` | `us.anthropic.claude-fable-5-2` |
| `sonnet-4.6` | `claude-sonnet-4-6` | `us.anthropic.claude-sonnet-4-6` |
| `opus-4.6` | `claude-opus-4-6` | `us.anthropic.claude-opus-4-6-v1` |

LiteLLM uses the Anthropic API names. The small/fast model defaults to Haiku 5.5.
The table comes from `internal/config/providers.json`, a copy of reposwarm-api's
`src/providers.json`; a running API server's bundle takes precedence.

If you set up RepoSwarm with an older CLI, your config or worker env may still hold
a retired model (for example `sonnet-3.5`, `claude-sonnet-4-20250514` or
`ANTHROPIC_SMALL_FAST_MODEL=claude-haiku-4-5-20241022`). `reposwarm doctor` flags
each one and prints the command that fixes it; it does not edit your files.

## Configurable Keys

Set via `reposwarm config set <key> <value>`:

| Key | Default | Description |
|-----|---------|-------------|
| `apiUrl` | `http://localhost:3000/v1` | API server URL |
| `apiToken` | — | Bearer token |
| `region` | `us-east-1` | AWS region |
| `defaultModel` | — (worker's own model) | Model sent with each run. Sent only once you choose one (`config model set`, `config set defaultModel`, `config provider setup --model`); until then the worker uses its own `ANTHROPIC_MODEL`. `config set defaultModel ""` goes back to that |
| `chunkSize` | `10` | Display only: `config show` prints it, no run uses it. A chunk size is sent only with `investigate --chunk-size`, and the API ignores it on single-repo runs |
| `installDir` | `~/.reposwarm` | Local installation directory |
| `temporalPort` | `7233` | Temporal gRPC port |
| `temporalUiPort` | `8233` | Temporal UI port |
| `apiPort` | `3000` | API server port |
| `uiPort` | `3001` | Web UI port |
| `bindAddress` | `127.0.0.1` | Host address the local stack publishes the API and web page on. Only `127.0.0.1`, `::1` or `0.0.0.0` are accepted. With `0.0.0.0` anyone on the network controls the stack through the web page with no login. Postgres, Temporal, Temporal UI and DynamoDB Local always stay on `127.0.0.1`. Apply to an existing install with `reposwarm upgrade all` |
| `mountAwsDir` | `auto` | `auto` mounts `~/.aws` read-only into the local worker when its identity needs it (it can then read every profile there); `off` never mounts it |
| `hubUrl` | — | Project hub URL |
| `provider` | — (`anthropic`) | LLM provider (`anthropic`, `bedrock`, `litellm`). A change of provider also rewrites a saved `defaultModel` or `smallModel` that is one of the old provider's built-in IDs for the new provider and drops the model pins, as `config provider set` does; it does not update the worker |
| `awsRegion` | — | AWS region for Bedrock |
| `proxyUrl` | — | LiteLLM proxy URL. A saved `proxyKey` stays when you change it: set the new proxy's key too |
| `proxyKey` | — | LiteLLM proxy API key |
| `smallModel` | — | Fast/cheap model for triage tasks (alias or full ID) |

## Development

```bash
go test ./...              # Tests
go vet ./...               # Lint
go build ./cmd/reposwarm   # Build
```

CI: GitHub push → tests on the Go version from `go.mod` (1.27) → Cross-compile (darwin/linux × arm64/amd64) → GitHub Release

## Ecosystem

| Project | Docker Image |
|---------|-------------|
| [reposwarm](https://github.com/reposwarm/reposwarm) (worker) | `ghcr.io/reposwarm/worker:latest` |
| [reposwarm-api](https://github.com/reposwarm/reposwarm-api) | `ghcr.io/reposwarm/api:latest` |
| [reposwarm-ui](https://github.com/reposwarm/reposwarm-ui) | `ghcr.io/reposwarm/ui:latest` |
| **reposwarm-cli** (this repo) | — (binary install) |
| [reposwarm-askbox](https://github.com/reposwarm/reposwarm-askbox) | `ghcr.io/reposwarm/askbox:latest` |

All Docker images are multi-arch (`linux/amd64` + `linux/arm64`), published automatically on every push to `main` that changes code (a change to docs alone publishes nothing).

## License

MIT
