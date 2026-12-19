# hola: guide for AI agents

`hola` manages a [hola.cloud](https://hola.cloud) project as code: one
`hola.yaml` describes databases, a static site and JavaScript lambdas, and
`hola deploy` makes an environment match it. Deploys are deterministic and
idempotent: a second deploy changes nothing.

Use it through the MCP server (`hola mcp`, tools `hola_*`) or the CLI with
`--json`. Both give the same JSON and the same errors.

## Safe workflow

1. Edit `hola.yaml` and the files it points to.
2. `hola_validate` (`hola validate --json`): fix every error.
3. `hola_plan` (`hola plan --json`): review `changes[].action`
   (`create`, `update`, `delete`, `noop`, `orphan`), `summary` and `warnings`.
   Tell the user what will change.
4. `hola_deploy` with `confirm: true` (`hola deploy --json`).
5. `hola_plan` again: it must show no changes.
6. `hola_logs` (`hola logs --json --tail 50`) to check the lambdas, and
   `hola_open` for the URL.

Rules:

- Never use `prune` (`--prune`) unless the user asked to delete resources:
  it deletes every `orphan` of the plan (lambdas, databases, collections,
  indexes, files that are not in `hola.yaml`). Data in a deleted database or
  collection is lost.
- To start from an existing project, `hola_pull` (`hola pull --dir <d>`)
  writes `hola.yaml` and the code; then plan must show no changes.
- Credentials come from `HOLA_API_KEY`/`HOLA_API_SECRET` or `hola login`
  (`~/.config/hola/credentials.json`). Never print, store or commit them, and
  never ask the user to paste a secret into the conversation: ask them to run
  `hola login` themselves.

## Local cloud: `hola dev`

`hola dev` runs hola.cloud locally for the project of the current directory
(Glue, inceptiondb, instantlogs, lambdas, files on 127.0.0.1), seeds a dev
project and API key, deploys `hola.yaml` to the implicit environment `dev`
(no need to declare it or to have a `project_id`) and redeploys when the
manifest, the static dir or a lambda file changes. Use it to try changes
before deploying anywhere else.

- Run `hola dev --json` in the background. One JSON object per line:
  wait for `{"event":"url","url":"http://<project>.localhost:18000/"}`,
  then after each edit wait for the next `deployed` (`applied`, `trigger`)
  or `error` (`phase`, `error.code`, `error.hint`). An `error` with phase
  `deploy` keeps hola dev running: fix the files and save.
  `error` with phase `service` or `start` means it stopped.
- While it runs, `--env dev` (CLI) or `env: "dev"` (MCP) targets it:
  `hola logs --env dev --json`, `hola plan --env dev`, `hola_resources`,
  `hola_db_find`. `hola dev --once` deploys to it and exits.
- Errors: `dev_not_running` (start `hola dev`), `dev_running` (one per
  project: use `--once`), `port_in_use` (`--port-base 18100`),
  `platform_binaries_missing` (the user runs
  `HOLA_SRC=<platform checkout> hola dev install`).
- State lives in `.hola/dev/` (git-ignored, keys 0600); `rm -rf .hola/dev`
  resets the local data. Never use ports 19000-19999 (shared e2e platform).
- Ctrl+C (SIGINT/SIGTERM) stops every service; do not kill the services
  one by one.

## Manifest essentials

```yaml
project: shop                          # logical name (required)
environments:                          # at least one
  prod: { project_id: project-... }    # domain defaults to hola.cloud
  staging: { project_id: project-..., domain: fulldump.net }
static:                                # optional static site from a bucket
  dir: public/                         # local directory (required)
  path: /                              # served at (default /)
  spa: false                           # true: unknown paths serve index
  bucket: site                         # default site
lambdas:
  - { name: save, method: POST, path: /api/items, file: api/save.js }
  - { name: load, method: GET, path: "/api/items/{id}", file: api/load.js }
databases:
  main:
    collections:
      items:
        indexes:
          - { name: by-id, field: id, type: map }          # map | fts: field
          - { name: by-date, type: btree, fields: [created_at] }
```

- Resources are identified by name; paths are relative to `hola.yaml`.
- The environment is `env` (`--env`), else `HOLA_ENV`, else the only one.
  `dev`, when not declared, is the local cloud of `hola dev`.
- Quote paths with `{...}` inside inline maps: `path: "/api/items/{id}"`.
- Lambdas must not live under the static path: with `static.path: /`, put
  them under a prefix such as `/api/`.
- In lambda code, `${db.<name>}`, `${bucket.<name>}` and `${env}` are
  replaced with the ids of the environment at deploy time. JavaScript
  template literals (`` `${x}` ``) are left alone; `$${db.main}` is a literal.

## Lambdas (JavaScript)

```js
var DB = "${db.main}";
var input = JSON.parse(body() || "{}");          // request body
var id = param("id");                             // path parameter {id}
var r = hola.fetch("inceptiondb", "/v1/databases/" + DB + "/collections/items:insert", {
  method: "POST", headers: { "Content-Type": "application/json" },
  body: JSON.stringify({ id: uuid(), name: input.name }),
});
if (r.error || r.statusCode >= 300) console.error("insert failed: " + (r.error || r.body));
setHeader("Content-Type", "application/json");
writeStatus(201);
write(JSON.stringify({ ok: true }));
```

`hola.fetch` calls the project's own services with a workload credential: no
API keys in the code. Queries: `POST .../collections/<c>:find` with
`{"filter": {...}, "limit": n}` or `{"index": "by-id", "value": "x"}`; the
response has one JSON document per line. `console.log`/`console.error` go to
the project logs (`hola_logs` with `source: lambda`).

## Common errors and fixes

Errors are `{"code", "message", "hint"}`; follow the hint.

| Code | Fix |
|---|---|
| `invalid_manifest` | run `hola_validate`, fix every listed error (line numbers for typos) |
| `invalid_template` | `${db.x}` names a database that is not in `databases:` |
| `manifest_not_found` | create `hola.yaml` (`hola init`) or pass the right `dir` |
| `unknown_env` | use one of the environments listed in the hint |
| `missing_credentials` | the user runs `hola login` or sets `HOLA_API_KEY`/`HOLA_API_SECRET` |
| `unauthenticated`, `forbidden` | wrong or revoked key: new key in console > project > API keys |
| `project_mismatch` | the key is of another project: fix `project_id` or the key (`hola_whoami`) |
| `confirmation_required` | deploy needs `confirm: true` (CLI: `--yes` to delete without a terminal) |
| `routers_unavailable` | old platform: retry with `skip_routers` (`--skip-routers`) |
| `network_error`, `dns_error` | platform unreachable: check `HOLA_DOMAIN`, `HOLA_PLATFORM_SCHEME`, `HOLA_PLATFORM_PORT` |
| `database_not_found`, `collection_not_found` | `hola_db_find`: check the names with `hola_resources`; `hola_deploy` creates the ones of `hola.yaml` |
| `dev_not_running` | start `hola dev` in the project directory (local cloud, env `dev`) |
| `path_outside_root` | MCP only: `dir` and the manifest paths must stay inside the server's working directory |

Plan warnings worth acting on: unverified hosts (verify the domain in the
console), duplicated names on the platform (only the first is managed), many
orphans (a project managed by hand: consider `hola_pull`).

CLI exit codes: 0 ok, 1 platform error, 2 usage/invalid manifest,
3 credentials, 4 confirmation needed, 5 network, 10 `plan --exit-code` with
changes.
