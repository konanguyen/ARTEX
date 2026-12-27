---
name: nuclei-scan
description: Use this skill when running targeted Nuclei vulnerability scans and ingesting results cleanly into ARTEX.
---

# Nuclei Targeted Vulnerability Scanning

Run targeted, low-noise Nuclei scans against in-scope HTTP/network services, write structured JSONL output to your intent working directory, and ingest results deterministically with `ingest_scan_output` instead of dumping raw scanner stdout into context.

## Workflow

1. **Choose narrow, high-signal templates first** based on known fingerprints (`list_assets` / `record_fact` observations):
   - Always pass explicit `-tags` or `-t` matching the discovered stack (e.g. `-tags cve,misconfig,exposure,panel` or technology-specific tags like `-tags spring,tomcat,nginx,wordpress,jenkins,graphql`).
   - Avoid blind full-template runs across large target lists unless the intent explicitly asks for a broad sweep.
   - Respect any task operation constraints (rate limits, custom headers, User-Agent, excluded paths).

2. **Write structured JSONL output to the intent working directory**:
   ```bash
   nuclei -l targets.txt \
     -tags cve,misconfig,exposure,default-login \
     -severity critical,high,medium \
     -jsonl -o nuclei.jsonl \
     -silent
   ```
   - For a single target URL, use `-u https://target.example`.
   - When the task has authenticated cookies/headers, pass `-H "Cookie: ..."` or `-H "Authorization: ..."`.

3. **Ingest deterministically with `ingest_scan_output`**:
   - Call `ingest_scan_output(path="nuclei.jsonl", format="nuclei")` so ARTEX parses every JSONL hit, upserts discovered services/endpoints into the asset graph, and returns a compact summary of matched templates, severities, and URLs without filling your context window with raw JSON.

4. **Verify every hit before calling `report_finding`**:
   - **Never report a raw Nuclei template match directly as a confirmed finding.**
   - Re-verify each promising hit manually (`curl`, `WebFetch`, browser, or `oast_token` / `oast_poll` for blind templates) to confirm exploitability and eliminate version-only false positives.
   - Once manually reproduced, call `report_finding` with reproducible command/HTTP evidence and real `traffic_refs` (if captured).
   - Record unconfirmed or informational hits concisely with `record_fact(confidence="inferred")` so the Planner can decide whether to dig deeper.
