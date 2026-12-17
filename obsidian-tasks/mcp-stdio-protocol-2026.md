---
id: mcp-stdio-protocol-2026
title: Support modern and legacy MCP discovery over stdio
status: done
priority: high
model_level: high
task_type: feature
tags:
    - mcp
    - stdio
acceptance_criteria:
    - Both server/discover and initialize serve the configured tools.
    - Invalid arguments and handler errors are reported as tool failures.
    - Cancelled waits release callers without cancelling detached runs.
verification_plan:
    - Exercise both protocol versions and error cases over JSON-RPC.
    - Run targeted tests with the race detector and make quality.
created_at: "2026-12-17T16:39:42.536909Z"
updated_at: "2026-12-17T16:49:19.197117Z"
---

## Body

Update the MCP transport and validate registered tools. Preserve legacy clients and detached workflow semantics.

## Acceptance Criteria

- Both server/discover and initialize serve the configured tools.
- Invalid arguments and handler errors are reported as tool failures.
- Cancelled waits release callers without cancelling detached runs.

## Verification Plan

1. Exercise both protocol versions and error cases over JSON-RPC.
2. Run targeted tests with the race detector and make quality.
