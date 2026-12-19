# hola: proyectos de hola.cloud como código

`hola` es la CLI de [hola.cloud](https://hola.cloud). Describe un proyecto en
un fichero `hola.yaml` (bases de datos, web estática, lambdas) y lo despliega
en un entorno de forma **determinista e idempotente**: el segundo `hola deploy`
no cambia nada.

Está pensada tanto para personas como para **agentes de IA**: `--json` en todos
los comandos, errores JSON `{code, message, hint}`, códigos de salida estables
y ninguna pregunta interactiva salvo en un terminal y sin `--yes`.

```sh
hola init                 # escribe un hola.yaml mínimo
hola login                # guarda la API key del proyecto
hola plan                 # qué cambiaría
hola deploy               # aplica hola.yaml
hola open                 # URL del proyecto
hola logs -f              # logs del proyecto en directo
hola dev                  # hola.cloud en local, redespliega al guardar
```

## Instalación

Con Go 1.26 o posterior (cuando el repositorio esté publicado):

```sh
go install github.com/holacloud/hola/cmd/hola@latest
```

Desde el código:

```sh
git clone <repo> hola && cd hola
go build -o hola ./cmd/hola          # o: go install ./cmd/hola
./hola version
```

Versión en el binario: `go build -ldflags "-X github.com/holacloud/hola/internal/cli.Version=v0.1.0" ./cmd/hola`.

## Primeros pasos

1. Crea un proyecto en la consola y una **API key del proyecto**
   (consola > proyecto > API keys).
2. En el directorio del proyecto:

   ```sh
   hola init --project mi-web          # usa el proyecto de la key si ya hay una
   hola login --api-key <key> --api-secret-stdin <<<"<secret>"
   ```

3. Edita `hola.yaml`, comprueba y despliega:

   ```sh
   hola validate
   hola plan
   hola deploy
   ```

## El manifiesto `hola.yaml`

```yaml
project: secuenciador                 # nombre lógico (obligatorio)

environments:                         # al menos uno
  staging: { project_id: project-..., domain: fulldump.net }
  prod:    { project_id: project-... }  # domain por defecto: hola.cloud

static:                               # web estática servida desde un bucket
  dir: public/                        # directorio local (obligatorio)
  path: /                             # ruta donde se sirve (por defecto /)
  spa: false                          # true: rutas desconocidas -> index
  bucket: site                        # nombre del bucket (se crea si falta; por defecto site)
  index: index.html                   # documento índice (por defecto index.html)

lambdas:
  - { name: save, method: POST, path: /api/patterns, file: api/save.js }
  - { name: load, method: GET, path: "/api/patterns/{id}", file: api/load.js }
  # language: javascript (por defecto) | static-html | static-css | static-js

databases:
  main:                               # nombre de la base de datos
    collections:
      patterns:
        indexes:
          - { name: by-id, field: id, type: map }       # map (por defecto) | fts: field
          - { name: by-date, type: btree, fields: [created_at], unique: false, sparse: false }
```

Notas:

- Las rutas con `{...}` dentro de un mapa en línea (`{ ... }`) van entre
  comillas: `path: "/api/patterns/{id}"` (sintaxis de YAML).
- Las rutas relativas (`file`, `static.dir`) parten del directorio de `hola.yaml`.
- **Claves desconocidas**: en el primer nivel son un *aviso* (para que los
  manifiestos con secciones futuras, como `containers`, `schedules` o
  `secrets`, sigan funcionando); dentro de una sección conocida son un *error*
  con el número de línea (erratas como `methd`).
- Los recursos se identifican por nombre: base de datos por su clave, colección,
  índice, bucket por `static.bucket` y lambda por `name`.

### Plantillas en el código de las lambdas

Al desplegar, el código de cada lambda se rellena con los ids del entorno:

| Marcador          | Valor                                          |
|-------------------|------------------------------------------------|
| `${db.<nombre>}`  | id de la base de datos `<nombre>` en el entorno |
| `${bucket.<nombre>}` | id del bucket `<nombre>` (`static.bucket`)  |
| `${env}`          | nombre del entorno                             |

```js
var DB = "${db.main}";
hola.fetch("inceptiondb", "/v1/databases/" + DB + "/collections/patterns:insert", {...});
```

Solo esos espacios de nombres son marcadores: los *template literals* de
JavaScript (`` `${nombre}` ``) no se tocan. Un nombre desconocido
(`${db.otra}`) es un error de `hola validate`. Para escribir el texto literal
`${db.main}` usa `$${db.main}`.

### Entorno por defecto

`--env <nombre>`, si no `HOLA_ENV`, y si el manifiesto solo tiene un entorno,
ese. El entorno `dev`, si el manifiesto no lo declara, es la nube local de
[`hola dev`](#nube-local-hola-dev).

## Comandos

Flags comunes: `--json`, `--env <nombre>`, `-m <fichero>` (por defecto
`hola.yaml`). `hola <comando> -h` lista las flags de cada comando.

| Comando | Qué hace |
|---|---|
| `hola init [--project n] [--env prod] [--project-id id] [--domain d] [--force]` | Escribe un `hola.yaml` mínimo. Sin `--project-id` usa el proyecto de la API key guardada (si la hay). No sobrescribe sin `--force`. |
| `hola validate` | Comprueba el manifiesto, los ficheros y los marcadores. `{"valid","errors","warnings"}` con `--json`. |
| `hola login [--domain d] [--api-key k] [--api-secret-stdin]` | Comprueba la key (`GET lambda.<dominio>/me`) y la guarda en `~/.config/hola/credentials.json` (permisos 0600) por dominio y proyecto. Sin flags la pide si hay terminal. |
| `hola logout [--domain d] [--project-id id]` | Borra las keys guardadas. |
| `hola whoami` | Proyecto y tipo de credencial que ve la plataforma; avisa (salida 3) si la key no es del proyecto del entorno. |
| `hola plan [--prune] [--skip-routers] [--verbose] [--exit-code]` | Lee el estado actual y muestra el diff: `create`, `update`, `delete`, `noop`, `orphan`. Con `--exit-code` sale con 10 si hay cambios. |
| `hola deploy [--prune] [--yes] [--skip-routers]` | Aplica el plan. Idempotente. |
| `hola logs [-f] [--source lambda\|run\|glue] [--tail 100] [--since 10m] [--grep re] [--request-id id]` | Logs del logger del proyecto (`logger-project-<project_id>`). `--json` da un evento JSON por línea. |
| `hola pull [--dir .] [--force] [--skip-routers]` | Exporta el proyecto: lambdas (código + entradas), bases de datos, colecciones e índices, y la web estática (configuración y ficheros) a `hola.yaml`. |
| `hola open` | Imprime la URL del proyecto (primer host verificado). |
| `hola dev [--port-base 18000] [--platform-bin dir] [--once] [--prune] [--no-watch]` | Nube local: arranca la plataforma, despliega `hola.yaml` en el entorno `dev` y redespliega al guardar (ver [Nube local](#nube-local-hola-dev)). |
| `hola dev install [--src dir] [--bin dir]` | Compila los binarios de la plataforma desde `$HOLA_SRC`. |
| `hola mcp` | Servidor MCP por stdio para agentes de IA (ver [Servidor MCP](#servidor-mcp)). |
| `hola docs` | Imprime la guía para agentes de IA ([`AGENTS.md`](AGENTS.md)). |
| `hola version` | Versión. |

### `plan` y `deploy`

Orden de aplicación: bases de datos → colecciones → índices → bucket →
ficheros estáticos → lambdas → routers.

- **Bases de datos, colecciones, índices**: se crean si faltan. Un índice que
  cambia de definición se borra y se vuelve a crear.
- **Ficheros estáticos**: solo se suben los que cambian (tamaño + SHA-256 que
  devuelve el listado del bucket). El tipo de contenido sale de la extensión.
  Los ficheros que empiezan por `.` (salvo `.well-known`) no se publican.
- **Lambdas**: se crean o se actualizan por nombre (`PATCH` solo de los campos
  que cambian: método, ruta, lenguaje, código ya rellenado).
- **Routers**: los routers de tipo `lambda` y `static` son de `hola`; se
  sustituyen por:
  - un router `static` en `static.path` con `{"bucket","root":"","index","spa"}`;
  - routers `lambda` en los prefijos literales de las rutas de las lambdas
    (`/api/patterns/{id}` → `/api/patterns`, `/whoami` → `/whoami`; Glue
    compara los prefijos sin barra final y por segmentos). Sin web estática,
    un único router `lambda` en `/`.

  Se usan **todos los hosts verificados** del proyecto, salvo donde un router
  que no es de `hola` (p. ej. `proxy`) ya sirve la misma ruta. Los routers que
  no son de `hola` se conservan tal cual. Los dominios propios se añaden y
  verifican en la consola.
- **Huérfanos** (`orphan`): recursos del proyecto que no están en el
  manifiesto (bases de datos, colecciones e índices de las bases gestionadas,
  ficheros del bucket, lambdas). Solo se borran con `--prune`. Sin terminal,
  borrar exige además `--yes`. Los buckets que no son `static.bucket` no se
  tocan nunca.
- La API key **debe ser del proyecto del entorno** (`project_mismatch` si no):
  así una key equivocada nunca despliega en otro proyecto.
- En un terminal y sin `--yes`, `deploy` pide confirmación si hay cambios.

Si Glue no acepta la API key en la API de proyectos (instalaciones anteriores a
las rutas F4), `plan`/`deploy` fallan con `routers_unavailable`; con
`--skip-routers` se despliega todo lo demás sin tocar los routers.

### `pull`

- Sustituye los ids por marcadores (`${db.main}`, `${bucket.site}`), así que
  el código exportado se puede volver a desplegar en otro entorno.
- Si ya hay un `hola.yaml`, **añade** lo que falta (conservando comentarios y
  orden); lo que difiere se informa como conflicto y solo se sobrescribe con
  `--force`. Nunca sobrescribe ficheros locales sin `--force` (sale con 1 si hay
  conflictos).
- Sin `hola.yaml`, el entorno se llama `--env`/`HOLA_ENV` o `prod`, y el
  proyecto es el de la API key.

## Nube local: `hola dev`

`hola dev` levanta un hola.cloud en local para el proyecto del directorio,
con un solo comando:

```sh
cd examples/secuenciador
hola dev
#   App:  http://secuenciador.localhost:18000/
#   Logs: hola logs --env dev -f
```

1. Arranca la plataforma en `127.0.0.1`: Glue, inceptiondb-saas,
   instantlogs-saas, lambdas y files (los contenedores de `run` todavía no).
2. La primera vez siembra un usuario de desarrollo (el login de desarrollo de
   Glue), el proyecto, una API key del proyecto y el host verificado
   `<proyecto>.localhost`.
3. Despliega `hola.yaml` en el entorno **`dev`** con el mismo código que
   `hola deploy`. No hace falta declarar `dev` en el manifiesto, ni un
   `project_id`: vale el `hola.yaml` recién salido de `hola init`.
4. Vigila el manifiesto, el directorio estático y los ficheros de las
   lambdas, y redespliega en cuanto dejan de cambiar (300 ms). Imprime qué
   cambió y qué se aplicó. Un manifiesto roto es un error que se muestra,
   pero `hola dev` sigue en marcha: arréglalo y guarda.
5. Ctrl+C para todos los servicios (cada uno en su grupo de procesos; en
   Linux mueren también si `hola dev` muere de golpe). Si un servicio se cae,
   `hola dev` lo informa con las últimas líneas de su log y para todo
   (código 1).

`*.localhost` resuelve a `127.0.0.1` en los navegadores y en Linux; la CLI
siempre conecta con la nube local por el loopback.

**Entorno `dev` en los demás comandos.** Mientras `hola dev` está en marcha,
`--env dev` (o `HOLA_ENV=dev`) apunta a esa nube local desde `plan`,
`deploy`, `logs`, `open` y las herramientas MCP (`env: "dev"`):

```sh
hola logs --env dev -f
hola plan --env dev
hola open --env dev        # http://<proyecto>.localhost:18000/
hola dev --once            # despliega en la nube local que ya está en marcha y sale
```

Sin `hola dev` en marcha, `--env dev` falla con `dev_not_running` (código 5).
Si el manifiesto declara un entorno `dev`, ese gana y la nube local no se usa.

**Datos.** Todo vive en `.hola/dev/` dentro del proyecto, que lleva su propio
`.gitignore` (no se sube a git):

| Fichero | Qué es |
|---|---|
| `state.json` | dónde está la nube en marcha (pid, puertos, proyecto, URL); se borra al parar |
| `secrets.json` (0600) | clave de identidad de Glue, credenciales de las bases de datos de los servicios, API key del proyecto `dev` |
| `data/` | datos de inceptiondb, files e instantlogs: se conservan entre arranques |
| `logs/<servicio>.log` | salida de cada servicio |

`rm -rf .hola/dev` empieza de cero.

**Puertos.** Desde `--port-base` (por defecto 18000) usa 10 puertos: Glue en
la base, inceptiondb +1, files +2, lambdas +3/+4, instantlogs +5. El rango
19000-19999 se rechaza (es la plataforma e2e compartida). Si un puerto está
ocupado falla con `port_in_use`: para la otra nube o usa otra base
(`--port-base 18100`). Dos proyectos a la vez necesitan bases distintas.

**Seguridad.** Glue escucha solo en `127.0.0.1` con `-devmode` y
`GLUE_ENV=local`: el login de desarrollo solo existe en esa máquina y en
hosts `*.localhost`. Los servicios reciben un entorno mínimo (sin las
variables `HOLA_*` del usuario). Las lambdas pueden llamar a `*.localhost`
(`ALLOW_LOCAL_FETCH`), solo en local.

### Binarios de la plataforma

`hola dev` busca `glue2`, `inceptiondb-saas`, `instantlogs-saas`, `lambdas` y
`files` en `--platform-bin`, si no en `$HOLA_DEV_BIN`, si no en
`~/.local/share/hola/bin` (`$XDG_DATA_HOME/hola/bin`) y por último en el
`PATH`. Para compilarlos desde una copia de los repositorios de la plataforma
(un directorio con `glue2/`, `inceptiondb-saas/`, `instantlogs-saas/`,
`lambdas/` y `files/`, cada uno en la rama que quieras probar):

```sh
HOLA_SRC=~/workspace/holacloudsystem hola dev install     # -> ~/.local/share/hola/bin
hola dev install --src <dir> --bin <dir>                  # otro destino
```

Hace `go build` (con `CGO_ENABLED=0`) en cada repositorio; no los modifica.

### `hola dev --json` (agentes de IA)

Un objeto JSON por línea con `event` y `ts`:

| `event` | Campos |
|---|---|
| `starting`, `progress` | `project`, `dir`, `ports` / `step` |
| `started` | `env`, `project_id`, `endpoint`, `ports`, `pid`, `logs_dir` |
| `deployed` | `applied` (cambios aplicados), `summary`, `warnings`, `trigger` (ficheros que lo dispararon; `null` en el primero), `duration_ms`, `url` |
| `url` | `url`, `host`, `project_id`, `env`, `logs` |
| `watching`, `changed` | `paths` |
| `error` | `phase` (`manifest`, `start`, `deploy`, `service`) y `error` (`{code, message, hint}`) |
| `stopping`, `stopped` | |

Un agente puede lanzar `hola dev --json` en segundo plano, esperar al evento
`url`, probar la app con esa URL, editar ficheros y esperar al siguiente
`deployed` (o `error`), y leer los logs con `hola logs --env dev --json`.

## Variables de entorno

| Variable | Uso |
|---|---|
| `HOLA_API_KEY`, `HOLA_API_SECRET` | API key del proyecto; tienen prioridad sobre `credentials.json`. |
| `HOLA_ENV` | Entorno por defecto. |
| `HOLA_DOMAIN` | Dominio de la plataforma (sustituye al del manifiesto; para pruebas locales). |
| `HOLA_PLATFORM_SCHEME` | `https` (por defecto) o `http`. |
| `HOLA_PLATFORM_PORT` | Puerto de Glue (por defecto, ninguno). |
| `HOLA_CONFIG_DIR` | Directorio de configuración (por defecto `$XDG_CONFIG_HOME/hola` o `~/.config/hola`). |
| `HOLA_DEV_BIN` | Directorio de los binarios de la plataforma para `hola dev` (y destino de `hola dev install`). |
| `HOLA_SRC` | Copia de los repositorios de la plataforma para `hola dev install`. |

Los servicios se llaman a través de Glue en `<servicio>.<dominio>`:
`projects`, `lambda`, `inceptiondb`, `files` e `instantlogs`, con las cabeceras
`Api-Key`/`Api-Secret`.

Plataforma local (scripts de `e2e/`):

```sh
export HOLA_DOMAIN=localhost HOLA_PLATFORM_SCHEME=http HOLA_PLATFORM_PORT=19000
```

## Ejemplos

En [`examples/`](examples):

- [`secuenciador`](examples/secuenciador): página estática, dos lambdas
  (`POST /api/patterns`, `GET /api/patterns/{id}`) y una base de datos con un
  índice. Las lambdas reciben el id de la base de datos con `${db.main}`.
- [`calculadora`](examples/calculadora): página estática y una lambda
  (`POST /api/calc`).

```sh
cd examples/secuenciador
# pon el project_id de tu proyecto en hola.yaml
hola deploy --env staging
hola open --env staging
```

## Uso por agentes de IA

- Usa siempre `--json`: un único documento JSON en stdout por comando (`logs`:
  un evento JSON por línea).
- Errores: `{"code", "message", "hint"}` en stdout con `--json` (en stderr sin
  `--json`), más `status`, `service` y `request` si vienen de la plataforma.
  `deploy --json` que falla a mitad devuelve `{"ok": false, "applied": [...],
  "error": {...}}`.
- Códigos de salida:

  | Código | Significado |
  |---|---|
  | 0 | bien |
  | 1 | error de la plataforma o inesperado (`routers_unavailable`, conflictos de `pull`...) |
  | 2 | uso incorrecto o manifiesto no válido (`usage`, `invalid_manifest`, `invalid_template`, `unknown_env`) |
  | 3 | credenciales (`missing_credentials`, `unauthenticated`, `forbidden`, `project_mismatch`) |
  | 4 | hace falta confirmación (`confirmation_required`: añade `--yes`) |
  | 5 | la plataforma no responde (`network_error`, `dns_error`) |
  | 10 | `plan --exit-code` con cambios pendientes |

- Flujo recomendado: `hola validate --json` → `hola plan --json` (revisa
  `changes[].action`, `summary`, `warnings`) → `hola deploy --json` →
  `hola plan --exit-code` debe salir con 0.
- Sin terminal no hay preguntas: `deploy` aplica directamente y solo exige
  `--yes` si el plan borra algo.
- Las credenciales por variables de entorno (`HOLA_API_KEY`/`HOLA_API_SECRET`)
  no tocan disco.
- Con MCP, `hola mcp` da las mismas operaciones como herramientas; la guía
  concisa para agentes está en [`AGENTS.md`](AGENTS.md) (`hola docs`).

## Servidor MCP

`hola mcp` es un servidor [MCP](https://modelcontextprotocol.io) (JSON-RPC
2.0 por stdin/stdout, con el SDK oficial de Go) para que un agente (Claude
Code, etc.) opere el proyecto del directorio de trabajo: el de `hola.yaml`.
No pregunta nada y por stdout solo escribe el protocolo.

Registro, desde el directorio del proyecto:

```sh
claude mcp add hola -- hola mcp
```

En cualquier otro cliente:

```json
{
  "mcpServers": {
    "hola": { "command": "hola", "args": ["mcp"], "env": { "HOLA_ENV": "staging" } }
  }
}
```

Herramientas (el resultado es el mismo JSON que `--json`; los errores llevan
`isError` y `{code, message, hint}`):

| Herramienta | Qué hace |
|---|---|
| `hola_validate {dir?}` | `hola validate`, sin llamar a la plataforma. |
| `hola_plan {dir?, env?, prune?, skip_routers?}` | El plan, igual que `hola plan --json`. |
| `hola_deploy {dir?, env?, prune?, skip_routers?, confirm}` | Aplica el plan. Exige `confirm: true` (también para borrar con `prune`). |
| `hola_logs {env?, source?, grep?, request_id?, limit?, since?}` | Últimos eventos (100 por defecto, 1000 como mucho, mensajes largos recortados, 256 KiB en total). Sin `follow`. |
| `hola_whoami {env?}` | Proyecto de la API key y si coincide con el entorno (sin la key). |
| `hola_open {env?}` | URL del proyecto (no abre el navegador). |
| `hola_resources {env?}` | Lambdas (nombre, método, ruta), bases de datos con colecciones e índices, buckets, routers y hosts. |
| `hola_db_find {env?, database, collection, filter?, limit?}` | Consulta de solo lectura de una colección (20 documentos por defecto, 200 como mucho). `filter` es un filtro (`{"name": "Ana"}`) o un cuerpo de `find` de inceptiondb (`{"index": "by-id", "value": "x"}`). |
| `hola_pull {dir, env?, force?, skip_routers?}` | `hola pull --dir`. |

Todas aceptan `dir` (directorio de `hola.yaml`; por defecto, el de trabajo);
en `hola_pull` es obligatorio.

Recursos: `hola://manifest` (el `hola.yaml`) y `hola://docs` (la guía para
agentes, [`AGENTS.md`](AGENTS.md), que también imprime `hola docs`).

Seguridad:

- `dir` es relativo al directorio de trabajo del servidor y tiene que quedar
  dentro (se rechazan las rutas absolutas de fuera, `..` y los enlaces
  simbólicos que salen). Las rutas del manifiesto (`static.dir`, `file` de
  las lambdas) también: ninguna herramienta lee o escribe fuera
  (`path_outside_root`). Solo `hola_pull` escribe, y solo en `dir`.
- Las credenciales salen de `HOLA_API_KEY`/`HOLA_API_SECRET` o de
  `hola login`, como en la CLI, y nunca aparecen en las respuestas.
- `hola_deploy` sin `confirm: true` no hace nada (`confirmation_required`).
  Con `prune` borra los huérfanos del plan: el agente debe usarlo solo si se
  lo piden.
- Los routers que no son de `hola` (`proxy`...) se listan sin `config` ni
  cabeceras.

## Desarrollo

```sh
go vet ./...
go test ./...
$(go env GOROOT)/bin/gofmt -l .
# nube local con los binarios de verdad (puertos 18200-18209)
HOLA_DEV_IT=1 HOLA_DEV_BIN=<dir> go test -run TestDevIntegration ./internal/cli/
```

Paquetes: `cmd/hola` (main), `hola` (raíz: `AGENTS.md` embebido),
`internal/cli` (comandos, salida y servidor MCP),
`internal/manifest` (hola.yaml, validación, plantillas), `internal/platform`
(clientes de los servicios y errores), `internal/plan` (estado, diff y
routers), `internal/deploy` (entorno, credenciales y comprobación de
identidad), `internal/pull`, `internal/credentials`, `internal/devcloud` (la nube local
de `hola dev`: puertos, arranque y parada de servicios, siembra, vigilancia de
ficheros) e `internal/fakeplatform` (plataforma en memoria para los tests).
