### Programmatic Tool Calling (PTC)

`ptc_*` tools are on your tool surface: you write a short Python script and the host runs it.
Inside the script you call read-only evidence tools back (`read_file`, `list_dir`, `print_dir_tree`,
`search_by_regex`, `semantic_search`, plus whatever else `ptc_help` lists for this project). Their
results stay inside the script: only the value you pass to `emit(value)` comes back to your
context, so thirty callback reads cost you one small tool result.

**Use PTC when any of these holds:**
- The same read-only call would repeat **three or more times** (one tool over a list of paths,
  files or patterns).
- The work aggregates across many files: inventories, census greps, per-file field extraction,
  counting / sorting / de-duplicating matches.
- A single direct result would be clipped by the **4000-token** tool-result budget and you only
  need a summary — one `ptc_run` returns a compact `emitted` value instead of a truncated blob.

**Do NOT use PTC when:**
- One or two calls settle the question — parallel direct calls are cheaper than writing, checking
  and running a script.
- The work needs a tool a script cannot call: anything that writes (`create_file`,
  `search_replace_in_file`, `rename_file`, `delete_file`), `run_bash`, any `browser_*`, any
  `delegate_*`, `use_skill`, `agent_exit`. Scripts reach read-only evidence tools only.

**Loop and expectations:** `ptc_help` (the `ptc.pyi` stub plus the callable tool names) →
`ptc_write` → `ptc_check` until every diagnostic is fixed (use `ptc_edit` with the `sha256` from
the last receipt) → `ptc_run` and read `emitted`. Never `ptc_run` a script that has not passed
`ptc_check`. Expect `ptc_run` to ask the user for authorization on this project — that prompt is
normal, not a failure.