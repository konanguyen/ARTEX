# ARTEX

Autonomous AI Penetration Testing System (Go backend + Next.js static UI).

- **Source & Releases**: https://github.com/konanguyen/ARTEX
- **Architectures**: `linux/amd64`, `linux/arm64`
- **Tags**: `latest`, `vX.Y.Z`, `X.Y.Z`
- **License**: AGPL-3.0

## Quick Start (Docker Compose)

```bash
git clone https://github.com/konanguyen/ARTEX.git
cd ARTEX
cp .env.example .env   # set POSTGRES_PASSWORD (and optional LLM API keys)
docker compose pull
docker compose up -d
```

Open `http://127.0.0.1:8787` (first visit to `/setup` creates the admin password).

## Included Tools

- **Recon & Scanning**: `nuclei`, `httpx`, `subfinder`, `katana`, `ffuf`, `dalfox`, `sqlmap`, `subdive`, `bbot`, `nmap`, `whois`, `ripgrep`
- **Browser Automation**: Node.js 22, `@playwright/mcp`, `@playwright/cli`, `playwright` + Chromium

## Ports & Volumes

- **Ports**: `8787` (Web UI / API), `8788` (HTTP proxy)
- **Volumes**:
  - `/app/data` — SQLite / task workspace data
  - `/app/keys` — signing & encryption keys (`jwt.key`, `secret.key`)
  - `/app/skills` — custom agent skills

## Key Environment Variables

- `ARTEX_PG_DSN` — PostgreSQL connection string
- `ANTHROPIC_API_KEY` / `OPENAI_API_KEY` — LLM provider keys (can also be configured in the Web UI)
- `ARTEX_LLM_PROVIDER`, `ARTEX_LLM_MODEL`, `ARTEX_LLM_BASE_URL`, `ARTEX_LLM_PROXY` — optional LLM overrides
- `ARTEX_JWT_KEY_DIR` — key directory (default `/app/keys` in compose)
- `ARTEX_ADMIN_PASSWORD` — optional headless initial password for user `ARTEX`
