# hola: guide for AI agents

`hola` manages a [hola.cloud](https://hola.cloud) project as code: one
`hola.yaml` describes databases, a static site, JavaScript lambdas, buckets,
queues, key-value collections, config, secrets and containers, and
`hola deploy` makes an environment match it. Deploys are deterministic and
idempotent: a second deploy changes nothing.

Use it through the MCP server (`hola mcp`, tools `hola_*`) or the CLI with
`--json`. Both give the same JSON and the same errors.

## Safe workflow

1. Edit `hola.yaml` and the files it points to.
2. `hola_validate` (`hola validate --json`): fix every error.
3. `hola_plan` (`hola plan --json`): review `changes[].action`
   (`create`, `update`, `delete`, `noop`, `orphan`, `missing`, `skip`),
   `summary`, `routes`, `limits` and `warnings`. Tell the user what will
   change. `routes.removed` are paths that answer now and will not: tell the
   user before deploying. `routes.kept` are served only for resources that are
   not in `hola.yaml`. `limits.exceeded` not empty: the plan of the account
   does not allow the containers and deploy refuses (`plan_limit`). `missing` is a
   secret without value: ask the user to run `hola secrets set NAME` in their
   terminal (deploy refuses until then). `app.mismatch: true` means that the
   project has another app (`app.deployed`): stop and ask the user, it is
   probably the wrong project or key.
4. `hola_deploy` with `confirm: true` (`hola deploy --json`).
5. `hola_plan` again: it must show no changes.
6. `hola_logs` (`hola logs --json --tail 50`) to check the lambdas, and
   `hola_open` for the URL.

Rules:

- Never use `prune` (`--prune`) unless the user asked to delete resources:
  it deletes every `orphan` of the plan (lambdas, databases, collections,
  indexes, files, empty buckets, queues and kv collections, project config keys and secrets that are
  not in `hola.yaml`, legacy per-container secrets in run) and stops orphan
  containers. It also stops serving the routes of those resources, even the
  static site whose bucket stays because it has files. Data in a deleted database or
  collection is lost. Orphans with `no_prune: true` (buckets, queues and kv
  collections with data, or not known to be empty) are
  never deleted.
- Never read, print, write or pass secret values. `secrets:` lists names
  only; values are stored by the user with `hola secrets set NAME` (stdin or
  `--from-env VAR`) as project secrets in Glue (encrypted, write-only: no API
  returns them). There is no MCP tool for it on purpose.
- To start from an existing project, `hola_pull` (`hola pull --dir <d>`)
  writes `hola.yaml` and the code; then plan must show no changes.
- Credentials come from `HOLA_API_KEY`/`HOLA_API_SECRET` or `hola login`
  (`~/.config/hola/credentials.json`). Never print, store or commit them, and
  never ask the user to paste a secret into the conversation: use the login
  below.

## Login and new projects

A person approves in the browser; you only run the command and pass on the URL
and the code. No secret goes through you.

1. Run `hola login --json` **in the background** (it waits up to 10 minutes; add
   `--domain <domain>` for another platform). For a new project, only if the user
   asked for it: `hola projects create "<name>" --json`.
2. The first line is `{"event":"authorize","verification_url_complete":...,
   "user_code":...}`. Give the user both, and tell them to check that the page
   shows that code. Never open the page or approve it yourself.
3. The last line is `{"event":"logged_in"|"created","project_id":...}`, or
   `{"event":"error","code":...}`: `access_denied` (the user said no: do not
   insist), `expired_token` (run it again when the user is ready),
   `device_login_unavailable` (old platform: the user creates an API key in the
   console and runs `hola login --with-key`).
4. Check `project_id` (`hola whoami --json`) before deploying.

`"reused": true` without an `authorize` line means that the folder already had a
project with a working key: there was nothing to approve. `hola login --browser
--json` chooses another project. The login associates the folder (and its
subfolders) with the project; `project_source` in `whoami`, `plan` and `deploy`
tells where the project comes from: `hola.yaml`, `folder`, `default` (the last
login: check it with the user before deploying). Do not run `hola logout` or
`--new-key` unless asked: they revoke keys.

The MCP server has no tool for this on purpose. After the login it uses the new
key without a restart. In CI (`CI` set) `hola login` never waits for a person:
use `HOLA_API_KEY`/`HOLA_API_SECRET`.

## Local cloud: `hola dev`

`hola dev` runs hola.cloud locally for the project of the current directory
(Glue, inceptiondb, instantlogs, lambdas, files on 127.0.0.1), seeds a dev
project and API key, deploys `hola.yaml` to the implicit environment `dev`
(no need to declare it or to have a `project_id`) and redeploys when the
manifest, the static dir or a lambda file changes. Use it to try changes
before deploying anywhere else. It does not run containers: they show up
as `skip` in the plan (with a warning) and everything else is deployed;
the same for `queues` and `kv`.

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
  app: {}                              # no project_id: $HOLA_PROJECT_ID, else the project of the API key
static:                                # optional static site from a bucket
  dir: public/                         # local directory (required)
  path: /                              # served at (default /)
  spa: false                           # true: unknown paths serve index
  bucket: site                         # default site
  headers: { X-Frame-Options: DENY }   # response headers; when declared, exactly these
lambdas:
  - { name: save, method: POST, path: /api/items, file: api/save.js }
  - { name: load, method: GET, path: "/api/items/{id}", file: api/load.js, include: [lib/util.js] }
databases:
  main:
    collections:
      items:
        indexes:
          - { name: by-id, field: id, type: map }          # map | fts: field
          - { name: by-date, type: btree, fields: [created_at] }
buckets: [uploads]                     # extra buckets; ${bucket.uploads}
queues: [jobs]                         # Queues (in memory: created again by the next deploy after a restart)
kv: [sessions]                         # KVNode collections
config: { GREETING: hola }             # NOT secret, project config in Glue: hola.config("GREETING"), container env
secrets: [API_TOKEN]                   # names only; values: hola secrets set (user); hola.secret("API_TOKEN"), container env
containers:                            # run services <project-id>/<name>
  - name: api                          # lowercase, digits, . _ -
    build: svc/                        # or image: nginx:1.27, or tag: v3 (already pushed)
    port: 8080                         # internal port (default 8080)
    path: /svc                         # Glue container router (optional)
    env: { MODE: dev, DB: "${db.main}" }   # on top of config; same placeholders as lambda code
    cpu: 0.5                           # default 0.5
    memory: 512Mi                      # default 512Mi
schedules:                             # validated only: NOT deployed (no cron yet)
  - { name: nightly, cron: "0 3 * * *", call: "lambda:save" }   # or http: /path
```

- Resources are identified by name; paths are relative to `hola.yaml`.
- The environment is `env` (`--env`), else `HOLA_ENV`, else the only one.
- `project_id` is optional: without it the environment targets
  `HOLA_PROJECT_ID` (using its stored key) or, else, the project of the API
  key in use. One repository then deploys to any project; always read the
  `project_id` of the plan before deploying.
  `dev`, when not declared, is the local cloud of `hola dev`.
- Quote paths with `{...}` inside inline maps: `path: "/api/items/{id}"`.
- Lambdas must not live under the static path: with `static.path: /`, put
  them under a prefix such as `/api/`.
- In lambda code and in `containers[].env`, `${db.<name>}`, `${bucket.<name>}`, `${config.<KEY>}`
  and `${env}` are replaced at deploy time. JavaScript template literals
  (`` `${x}` ``) are left alone; `$${db.main}` is a literal.
- Config and secrets are per project, stored in Glue. Lambdas read them at
  run time with `hola.config("KEY")` and `hola.secret("NAME")` (cached 30 s,
  `undefined` when missing): prefer them to `${config.KEY}` (which writes the
  value into the code) and never put secrets in `config`. Containers get
  both as env vars at deploy (precedence: platform `HOLA_*` > legacy run
  per-container secrets > project secrets > container `env` (+ config) >
  project config); after a config or secret change the plan redeploys them.
- Names of config and secrets: `^[A-Z_][A-Z0-9_]{0,63}$`; at most 200 of
  each, 32 KiB per value, 256 KiB per project.
- `include` puts JavaScript files before the code of the lambda, in order,
  as one script (no modules: `let`/`const` names must not repeat). Syntax
  errors name the file and line; run time errors have the line of the joined
  code. `hola pull` splits the files again.
- `static.headers`: when declared the router has exactly those headers
  (`{}` removes them all); when absent it keeps the ones it has. At most 32
  and 8 KiB; no `Set-Cookie`, `Content-Length`, `Content-Encoding`, `ETag`,
  `Last-Modified`, connection headers, `X-Hola-*`, `X-Glue-*`.
- A deploy without `--prune` keeps serving the static site and the lambdas
  of the project that are not in `hola.yaml`; a route of `hola.yaml` wins
  over an orphan's route with the same path.
- Buckets, queues, kv, containers: with the key present (even `[]`), the
  project's other ones are orphans. `--prune` deletes only empty buckets,
  queues and kv collections, and
  only stops containers (run has no delete), removing their container
  routers.
- Containers: `build` runs `docker build` locally and uploads the image
  (content-addressed tag, no push when unchanged); `image` exports a docker
  image (mutable tags such as `latest` are not re-detected); `tag` deploys a
  tag already in the project registry (no docker; `hola pull` writes it).
  Deploy waits until the deployment runs; container output:
  `hola_logs` with `source: run`. Container paths must differ from the
  static path and the lambda prefixes.

## Lambdas (JavaScript)

```js
var items = hola.db("main").collection("items");  // databases.main of hola.yaml
var input = JSON.parse(body() || "{}");           // request body
var token = hola.secret("API_TOKEN");             // project secret (never log it)
var id = param("id");                             // path parameter {id}

var item = items.insert({ id: uuid(), name: input.name });
json(201, item);                                  // status, headers and body
```

`hola.db(name).collection(name)` has `insert(doc | [docs])`,
`find({index, filter, reverse, skip, limit})` (an array, `[]` when nothing
matches; **1** document unless `limit` is given, `-1` = all), `findOne(query)` (or `null`),
`patch({filter, patch, limit})` and `remove({filter, limit})` (both change
**1** document unless `limit` is given, `-1` = all). Failures throw an error
with `code` and `status`.

`hola.fetch(service, path, options)` calls any service of the project with a
workload credential (no API keys in the code) and returns
`{statusCode, body, error}`. The InceptionDB HTTP API returns **1** document
when `:find` has no `limit`, one JSON document per line, and `204` for none.
Filter operators: `$eq $ne $gt $gte $lt $lte $in $nin $contains $and $or`; any
other is a `400 invalid_filter`.

What a client gets when no lambda answers: `404 lambda_not_found` (unknown
path), `405 method_not_allowed`, `500 lambda_error` (uncaught exception),
`504 lambda_timeout`, with a `request_id` for `hola_logs`.
`console.log`/`console.error` go to the project logs (`hola_logs` with
`source: lambda`).

## Common errors and fixes

Errors are `{"code", "message", "hint"}`; follow the hint.

| Code | Fix |
|---|---|
| `invalid_manifest` | run `hola_validate`, fix every listed error (line numbers for typos) |
| `invalid_template` | `${db.x}` names a database that is not in `databases:` |
| `manifest_not_found` | create `hola.yaml` (`hola init`) or pass the right `dir` |
| `unknown_env` | use one of the environments listed in the hint |
| `missing_credentials` | `hola login` (see above) or `HOLA_API_KEY`/`HOLA_API_SECRET` |
| `access_denied`, `expired_token`, `device_login_unavailable`, `person_required` | the login in the browser: see [Login and new projects](#login-and-new-projects) |
| `unauthenticated`, `forbidden` | wrong or revoked key: new key in console > project > API keys |
| `project_mismatch` | the key is of another project: fix `project_id` or the key (`hola_whoami`) |
| `confirmation_required` | deploy needs `confirm: true` (CLI: `--yes` to delete without a terminal) |
| `app_mismatch` | the project has another app: check `project_id` and the key. Only if the user wants to replace it (or renamed `project:`): `replace_app` (`--replace-app <name>`) |
| `routers_unavailable` | old platform: retry with `skip_routers` (`--skip-routers`) |
| `network_error`, `dns_error` | platform unreachable: check `HOLA_DOMAIN`, `HOLA_PLATFORM_SCHEME`, `HOLA_PLATFORM_PORT` |
| `database_not_found`, `collection_not_found` | `hola_db_find`: check the names with `hola_resources`; `hola_deploy` creates the ones of `hola.yaml` |
| `dev_not_running` | start `hola dev` in the project directory (local cloud, env `dev`) |
| `path_outside_root` | MCP only: `dir` and the manifest paths (also `containers[].build`) must stay inside the server's working directory |
| `missing_secrets` | the user runs `hola secrets set NAME` (never pass the value yourself) |
| `plan_limit` | the plan of the account has no room for the containers: read the message and the hint (stop another one, less `cpu`/`memory`, bigger plan). Ask the user, never stop containers on your own |
| `secrets_unavailable`, `secrets_disabled` | the platform has no project secrets (old Glue, or Glue without its secrets key): tell the user/operator |
| `deploy_failed` | the container exited or failed its probe: `hola_logs` with `source: run`, fix, deploy again |
| `docker_not_found`, `docker_failed` | docker is needed for `build`/`image` containers (`tag` needs none); read the docker output in the message |
| `tag_not_found` | the `tag:` of a container is not in the registry: push it or use `build`/`image` |

Plan warnings worth acting on: unverified hosts (verify the domain in the
console), duplicated names on the platform (only the first is managed), many
orphans (a project managed by hand: consider `hola_pull`).

CLI exit codes: 0 ok, 1 platform error, 2 usage/invalid manifest,
3 credentials, 4 confirmation needed, 5 network, 10 `plan --exit-code` with
changes, 130 login interrupted (Ctrl+C).
