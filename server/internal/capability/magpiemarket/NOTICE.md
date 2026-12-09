# Third-Party Data & Source Attribution

The bundled catalog snapshots in `bundled/` are synced via `scripts/sync-magpie-resources.mjs` from:

- **Magpie (`yetone/magpie`)** — MIT License (Copyright (c) 2026 yetone; see `server/internal/modelgateway/LICENSE.magpie`). Address normalization and `CustomAt` heuristics in `addr.go` are adapted from `internal/library/market_addr.go`.
- **Model Context Protocol Official Registry** (`market_servers.json`) — community MCP server registry metadata.
- **skills.sh** (`market_skills.json`) — community Agent Skill index pointing to upstream public GitHub repositories.
- **Anthropic Claude Plugins Official Marketplace (`anthropics/claude-plugins-official`)** (`market_claude.json`) — official & external Claude Code plugin directory.
