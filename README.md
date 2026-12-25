# hola: proyectos de hola.cloud como código

`hola` es la CLI de [hola.cloud](https://hola.cloud). Describe un proyecto en
un fichero `hola.yaml` (bases de datos, web estática, lambdas, buckets,
colas, clave-valor, configuración, secretos y contenedores) y lo despliega
en un entorno de forma **determinista e idempotente**: el segundo `hola deploy`
no cambia nada.

Está pensada tanto para personas como para **agentes de IA**: `--json` en todos
los comandos, errores JSON `{code, message, hint}`, códigos de salida estables
y ninguna pregunta interactiva salvo en un terminal y sin `--yes`.

```sh
hola init                 # escribe un hola.yaml mínimo
hola login                # autoriza este terminal en el navegador
hola projects create web  # o crea un proyecto, también desde el navegador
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

1. Autoriza este terminal. `hola login` muestra una página y un código; en el
   navegador, con tu sesión, compruebas el código, eliges un proyecto (o creas
   uno) y autorizas. La API key se guarda sin mostrarse:

   ```sh
   hola login                          # --domain <dominio> para otra instalación
   ```

2. En el directorio del proyecto:

   ```sh
   hola init --project mi-web          # usa el proyecto que has elegido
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
  # app: {}                           # sin project_id: el proyecto de la API key

static:                               # web estática servida desde un bucket
  dir: public/                        # directorio local (obligatorio)
  path: /                             # ruta donde se sirve (por defecto /)
  spa: false                          # true: rutas desconocidas -> index
  bucket: site                        # nombre del bucket (se crea si falta; por defecto site)
  index: index.html                   # documento índice (por defecto index.html)
  headers: { X-Frame-Options: DENY }  # cabeceras de respuesta (ver "Cabeceras de la web estática")

lambdas:
  - { name: save, method: POST, path: /api/patterns, file: api/save.js }
  - { name: load, method: GET, path: "/api/patterns/{id}", file: api/load.js }
  # include: [lib/util.js]            # ficheros JavaScript que van antes del código (ver "Código compartido")
  # language: javascript (por defecto) | static-html | static-css | static-js

databases:
  main:                               # nombre de la base de datos
    collections:
      patterns:
        indexes:
          - { name: by-id, field: id, type: map }       # map (por defecto) | fts: field
          - { name: by-date, type: btree, fields: [created_at], unique: false, sparse: false }

buckets: [uploads]                    # buckets además del de static (ver abajo)
queues: [jobs]                        # colas de Queues (ver "Colas y clave-valor")
kv: [sessions]                        # colecciones de KVNode

config:                               # configuración NO secreta del proyecto (Glue), versionada en git
  GREETING: hola
  MODE: prod

secrets: [API_TOKEN]                  # solo nombres: hola secrets set API_TOKEN (Glue, cifrados)

containers:                           # servicios de run (Docker)
  - name: api                         # repositorio <project-id>/api en el registry de run
    build: svc/                       # docker build de este directorio...
    # image: nginx:1.27               # ...o una imagen de Docker...
    # tag: v3                         # ...o un tag ya subido al registry del proyecto
    port: 8080                        # puerto interno (por defecto 8080)
    path: /svc                        # router container de Glue (opcional)
    env: { MODE: dev, DB: "${db.main}" }  # se suma a config (y lo sustituye); admite marcadores
    cpu: 0.5                          # por defecto 0.5
    memory: 512Mi                     # por defecto 512Mi (Ki/Mi/Gi, K/M/G o bytes)

schedules:                            # SOLO se validan (la plataforma no tiene cron)
  - { name: nightly, cron: "0 3 * * *", call: "lambda:save" }   # o http: /ruta
```

Notas:

- Las rutas con `{...}` dentro de un mapa en línea (`{ ... }`) van entre
  comillas: `path: "/api/patterns/{id}"` (sintaxis de YAML).
- Las rutas relativas (`file`, `static.dir`) parten del directorio de `hola.yaml`.
- **Claves desconocidas**: en el primer nivel son un *aviso* (para que los
  manifiestos con secciones futuras sigan funcionando con una CLI anterior);
  dentro de una sección conocida son un *error* con el número de línea
  (erratas como `methd`). Los errores de validación de `buckets`, `queues`, `kv`, `config`,
  `secrets`, `containers` y `schedules` también llevan el número de línea.
- Los recursos se identifican por nombre: base de datos por su clave, colección,
  índice, bucket por `static.bucket` o `buckets`, lambda por `name` y
  contenedor por `name` (servicio de run `<project-id>/<name>`).

### Buckets

`buckets: [uploads, ...]` crea buckets de files además del de `static`
(`${bucket.uploads}` da su id en el código de las lambdas). Con la clave
`buckets` presente (aunque sea `buckets: []`), los demás buckets del proyecto
son huérfanos; **`--prune` solo borra los vacíos**: un bucket con ficheros
sigue como huérfano (`no_prune: true` en el plan) y hay que vaciarlo en la
consola (files no borra los ficheros de un bucket borrado y un bucket con
ficheros son datos). Sin la clave `buckets`, los buckets que no son de
`static` no se tocan, como antes.

### Colas y clave-valor

`queues: [jobs, ...]` crea colas de Queues (`queues.<dominio>`) y `kv:
[sessions, ...]` colecciones de KVNode (`kvnode.<dominio>`) si faltan. Son solo
nombres: letras, dígitos, `-`, `_` y `.`, empezando por letra o dígito; hasta
128 caracteres las colas y 83 las colecciones.

- Con la clave presente (aunque sea `[]`), las demás colas o colecciones del
  proyecto son huérfanas. Sin la clave, ni se leen.
- **`--prune` solo borra las que están vacías**, y lo comprueba otra vez justo
  antes de borrar. Si tienen mensajes o claves, o si no se puede saber, siguen
  como huérfanas (`no_prune: true`) y el plan dice por qué.
- Las colas viven **en memoria** en el servicio: tras un reinicio pueden faltar
  (con sus mensajes) y el siguiente `hola deploy` las crea otra vez.
- `hola dev` no tiene estos servicios: el plan los lista como `skip`, con un
  aviso.

### Cabeceras de la web estática

`static.headers: {Nombre: valor}` añade cabeceras a las respuestas de la web
estática (se guardan como `HeadersOut` de su router):

```yaml
static:
  dir: public/
  headers:
    X-Frame-Options: DENY
    Content-Security-Policy: "default-src 'self'"
```

- Declarada, es **toda** la verdad: las cabeceras del router que no estén se
  quitan (`headers: {}` las quita todas). Sin `headers`, el router conserva las
  que tenga.
- El plan nombra las que cambian: `static headers +Nueva ~Cambiada -Quitada`.
- Límites: 32 cabeceras y 8 KiB en total (nombres y valores). No se admiten
  valores vacíos ni con saltos de línea, ni las cabeceras que describen un
  fichero o la conexión, ponen cookies o son de la plataforma: `Content-Length`,
  `Content-Encoding`, `Content-Range`, `Transfer-Encoding`, `Trailer`, `ETag`,
  `Last-Modified`, `Connection`, `Keep-Alive`, `Proxy-*` de conexión, `TE`,
  `Upgrade`, `Set-Cookie`, `Set-Cookie2`, `Clear-Site-Data`, `X-Hola-*`,
  `X-Glue-*` y `X-Holacloud-*`.

### Configuración y secretos

Glue guarda la configuración y los secretos **por proyecto** (la API de
proyectos, `projects.<dominio>/v0/projects/{id}/config` y `/secrets`). Los
secretos se cifran (AES-256-GCM) y son de **solo escritura**: ninguna API ni
salida de `hola` devuelve su valor; solo lo leen las lambdas y los
contenedores del propio proyecto.

- `config: {CLAVE: valor}` son valores **no secretos**, versionados en git.
  `hola deploy` los guarda en Glue (`create`/`update`/`noop` por clave; con la
  clave `config:` presente, las claves de Glue que no están en el manifiesto
  son huérfanas y `--prune` las borra).
  - Lambdas: `hola.config("CLAVE")` (recomendado: lee el valor de Glue, cacheado
    30 s, sin redesplegar) o el marcador `${config.CLAVE}` (se escribe en el
    código al desplegar; sigue funcionando).
  - Contenedores: variables de entorno. `hola` sigue poniéndolas también en el
    `env` del servicio (`config` + `env` del contenedor), así que un cambio de
    `config` redespliega los contenedores.
- `secrets: [NOMBRE]` declara **solo los nombres**. Los valores nunca están en
  `hola.yaml`, en el plan ni en ninguna salida:

  ```sh
  hola secrets set API_TOKEN                 # valor por stdin (sin eco en un terminal)
  printf %s "$TOKEN" | hola secrets set API_TOKEN
  hola secrets set API_TOKEN --from-env TOKEN
  hola secrets list                          # presente/falta (nombres y fecha, nunca valores)
  hola secrets unset API_TOKEN
  ```

  - Lambdas: `hola.secret("NOMBRE")` (cacheado 30 s; `undefined` si no
    existe). Nunca pongas secretos en `config`: con `${config.X}` el valor
    acaba escrito en el código.
  - Contenedores: run pide a Glue la configuración y los secretos del
    proyecto **al desplegar** y los inyecta como variables de entorno. Si Glue
    no responde, el despliegue falla (nunca arranca sin secretos).
    Precedencia en el contenedor (de más a menos): variables `HOLA_*` de la
    plataforma > secretos por servicio de run (antiguos) > secretos del
    proyecto > `env` del servicio (`config` + `env`) > `config` del proyecto.
  - El plan muestra cada secreto como `noop` (*present*) o `missing`; `hola
    deploy` **se niega** a desplegar si falta alguno (`missing_secrets`, sale
    con 2) sin cambiar nada. Si la configuración o los secretos del proyecto
    cambiaron después del despliegue de un contenedor, el plan lo redespliega
    (`project config or secrets changed`). Con la clave `secrets:` presente,
    los secretos de Glue que no están en la lista son huérfanos (`--prune` los
    borra).
- **Migración** desde los secretos por contenedor de run (versiones anteriores
  de `hola`): siguen llegando al contenedor y **ganan** al secreto del
  proyecto con el mismo nombre. El plan los muestra como huérfanos
  `secret <contenedor>/<NOMBRE>` (*legacy*) y `--prune` los borra. Pasos:
  `hola secrets set NOMBRE` (ahora en Glue) y `hola deploy --prune`.
- Nombres válidos: `^[A-Z_][A-Z0-9_]{0,63}$` (mayúsculas, dígitos y `_`);
  `HOLA_*` está reservado; un nombre no puede estar en `config`/`env` y en
  `secrets` a la vez. Límites de Glue: 200 claves de config y 200 secretos,
  32 KiB por valor y 256 KiB en total por proyecto.
- Una Glue sin configuración de proyecto (anterior) responde 404: el plan
  falla con una pista si el manifiesto tiene `config:` o `secrets:`.

### Contenedores

Cada contenedor es un servicio de run, el repositorio `<project-id>/<name>`
de su registry. Su imagen sale de **una** de:

- `build: dir/`: `docker build` local del directorio (con su `Dockerfile`).
  El tag es `build-<hash>` del contexto (ficheros no excluidos por
  `.dockerignore`, sin `.git`), así que sin cambios no hay build ni subida.
- `image: ref`: una imagen de Docker (`docker pull` si no está en local). El
  tag es `img-<hash de la referencia>`: un tag mutable (`latest`) que cambia
  de contenido **no** se detecta; usa versiones o digests.
- `tag: v3`: un tag ya subido al registry del proyecto (sin Docker): sirve
  para volver a una versión anterior y es lo que escribe `hola pull`.

Al desplegar, `hola` guarda la configuración (`port`, `cpu`, `memory`, `env`
= `config` + `env`; los demás campos de run, como volúmenes o ficheros, se
conservan), y si el tag cambia **sube la imagen sin `docker push` ni `docker
login`**: `docker save` (formato OCI, Docker 25 o posterior) y subida de las
capas que falten y del manifiesto a `run.<dominio>/v2` con la API key del
proyecto (HTTP Basic a través de Glue). run despliega con cada manifiesto
subido. Si solo cambia la configuración o los secretos, `hola` pide un
redespliegue (`/api/service/deploy`). Después espera a que el despliegue
esté `running` (o falla con `deploy_failed`; `hola logs --source run` muestra
la salida del contenedor). Con snap Docker el directorio de `build` debe
estar bajo `$HOME`. `HOLA_DOCKER` cambia el binario de Docker.

Con `path`, el contenedor se sirve en esa ruta con un router `container` de
Glue (`{"type":"container","paths":[path],"config":{"service":name}}`; run
elige el servicio por `X-Holacloud-Service`). Sin `path` no se enruta (p. ej.
un *worker*). Las rutas no pueden coincidir con la de `static` ni con las de
las lambdas.

El `env` de un contenedor admite los mismos marcadores que el código de las
lambdas (`${db.x}`, `${bucket.x}`, `${env}`, `${config.X}`; ver
[Plantillas](#plantillas-en-el-código-de-las-lambdas)): los ids de lo que crea
el propio deploy se resuelven al aplicarlo. Cualquier otro `${...}` se deja
como está; para el texto literal `${db.main}` escribe `$${db.main}`. Los
valores de `config` no se rellenan.

**Límites del plan.** Si el deploy arranca, reanuda o amplía contenedores, el
plan consulta los límites de la cuenta en run (`GET /api/plan`): contenedores
activos en todos sus proyectos, CPU y memoria (por contenedor y en total) y
variables de entorno. Solo cuenta lo que el deploy añade: lo que ya está activo
se puede volver a desplegar siempre. `--json` lo da en `limits`
(`plan`, `containers`, `adds`, `max_containers`, `exceeded[]`). Si no cabe,
`hola deploy` **se niega** sin cambiar nada (`plan_limit`, sale con 2). Si no se
pueden leer los límites, es solo un aviso. Con `--prune`, los contenedores
huérfanos se detienen después de arrancar los nuevos, salvo que solo quepan
deteniéndolos antes: entonces lo hace así y lo avisa (sus rutas fallan hasta que
termina el deploy).

Huérfanos: con la clave `containers` presente (aunque sea `[]`), los demás
servicios de run del proyecto son huérfanos. **run no tiene API para borrar
servicios**: `--prune` los **detiene** (`stop`: sin contenedores, con sus
imágenes y configuración) y quita sus routers `container`; un servicio
detenido deja de aparecer en el plan.
Un contenedor del manifiesto detenido se reanuda en el siguiente deploy.

### Schedules (solo validación)

`schedules: [{name, cron, call: lambda:<nombre> | http: <ruta>}]` se valida
(cron de 5 campos o `@daily`..., la lambda debe existir) pero **no se
despliega**: el servicio `scheduler` de hola.cloud es una cola de tareas con
*leases* (`POST /schedulers/{id}/tasks` con `delay`/`future`, que un worker
reserva con `reserve`); no tiene tareas recurrentes (cron está en su
ROADMAP) ni ejecuta llamadas HTTP o lambdas por sí mismo. Sí acepta la
identidad del proyecto a través de Glue (`X-Hola-Identity`, API keys de
proyecto). El plan muestra cada schedule como `skip`.

### Plantillas en el código de las lambdas

Al desplegar, el código de cada lambda se rellena con los ids del entorno:

| Marcador          | Valor                                          |
|-------------------|------------------------------------------------|
| `${db.<nombre>}`  | id de la base de datos `<nombre>` en el entorno |
| `${bucket.<nombre>}` | id del bucket `<nombre>` (`static.bucket` o `buckets`) |
| `${env}`          | nombre del entorno                             |
| `${config.<CLAVE>}` | valor de `CLAVE` en `config` (no secreto)    |

```js
var DB = "${db.main}";
hola.fetch("inceptiondb", "/v1/databases/" + DB + "/collections/patterns:insert", {...});
```

Solo esos espacios de nombres son marcadores: los *template literals* de
JavaScript (`` `${nombre}` ``) no se tocan (pero `` `${config.x}` `` sí es un
marcador: escríbelo `$${config.x}` si es JavaScript). Un nombre desconocido
(`${db.otra}`) es un error de `hola validate`. Para escribir el texto literal
`${db.main}` usa `$${db.main}`.

### Código compartido entre lambdas (`include`)

```yaml
lambdas:
  - { name: save, method: POST, path: /api/items, file: api/save.js, include: [lib/util.js] }
```

`include` es una lista de ficheros JavaScript (rutas relativas a `hola.yaml`)
que se ponen, en ese orden, **antes** del código de la lambda. No son módulos:
es un solo script, así que lo que declaran es global y un nombre repetido con
`let`/`const` es un error. Los marcadores se rellenan en todos.

- Cada parte va detrás de un comentario (`// hola:include lib/util.js` y
  `// hola:lambda`). Los errores de sintaxis de `validate` y `deploy` dicen el
  fichero y la línea; en los errores en ejecución la línea es la del código
  unido.
- Cambiar un fichero incluido actualiza todas las lambdas que lo usan; `hola
  dev` también los vigila.
- `hola pull` vuelve a separar los ficheros. Si no puede hacerlo con seguridad
  (ruta fuera del directorio, oculta o que no es `.js`, o versiones distintas
  del mismo fichero), deja todo el código en el fichero de la lambda y avisa.

### Entorno por defecto

`--env <nombre>`, si no `HOLA_ENV`, y si el manifiesto solo tiene un entorno,
ese. El entorno `dev`, si el manifiesto no lo declara, es la nube local de
[`hola dev`](#nube-local-hola-dev).

### Un repositorio, varios proyectos

`project_id` es opcional. Un entorno sin él (`prod: {}`) despliega en el
proyecto de `HOLA_PROJECT_ID` si está definida y, si no, en el de
`HOLA_API_KEY`, el de la carpeta (ver
[Carpetas y proyectos](#carpetas-y-proyectos)) o el del último `hola login` de
ese dominio. Así el mismo `hola.yaml`, sin ids, sirve para cualquier proyecto:
clonar, `hola login` y `hola deploy`.

```sh
hola login                                  # eliges el proyecto 1: la carpeta lo usa
hola deploy
hola login --browser                        # eliges el proyecto 2: ahora usa este
hola deploy
HOLA_PROJECT_ID=project-<1> hola deploy     # vuelve al proyecto 1 con su key guardada
```

`hola plan`/`deploy` imprimen el proyecto de destino y, en un terminal,
`deploy` pide confirmación con su id. Con `project_id` (o `HOLA_PROJECT_ID`)
una key de otro proyecto falla con `project_mismatch`.

## Comandos

Flags comunes: `--json`, `--env <nombre>`, `-m <fichero>` (por defecto
`hola.yaml`). `hola <comando> -h` lista las flags de cada comando.

| Comando | Qué hace |
|---|---|
| `hola init [--project n] [--env prod] [--project-id id] [--domain d] [--force]` | Escribe un `hola.yaml` mínimo. Sin `--project-id` usa el proyecto de la API key guardada (si la hay). No sobrescribe sin `--force`. |
| `hola validate` | Comprueba el manifiesto, los ficheros y los marcadores. `{"valid","errors","warnings"}` con `--json`. |
| `hola login [--domain d] [--browser] [--new-key] [--no-browser]` | Autoriza este terminal en el navegador y guarda una API key del proyecto elegido en `~/.config/hola/credentials.json` (permisos 0600), por dominio y proyecto (ver [Login en el navegador](#login-en-el-navegador)). |
| `hola login --api-key k --api-secret-stdin`, `--with-key` | Sin navegador, para CI y scripts: comprueba una key de la consola (`GET lambda.<dominio>/me`) y la guarda. Con `HOLA_API_KEY` y `HOLA_API_SECRET` definidas, `hola login` guarda esas. `--with-key` la pide en el terminal. |
| `hola projects create <nombre> [--domain d] [--no-browser]` | Crea un proyecto, que apruebas en el navegador, y guarda una API key suya. |
| `hola logout [--domain d] [--project-id id \| --all]` | Cierra el proyecto de la carpeta (o el indicado, o todos los del dominio): borra su key y olvida sus carpetas. Revoca las que creó `hola login` en el navegador. |
| `hola whoami` | Proyecto, de dónde sale (`project_source`) y tipo de credencial que ve la plataforma; avisa (salida 3) si la key no es del proyecto del entorno. |
| `hola plan [--prune] [--skip-routers] [--verbose] [--exit-code]` | Lee el estado actual y muestra el diff: `create`, `update`, `delete`, `noop`, `orphan`. Con `--exit-code` sale con 10 si hay cambios. |
| `hola deploy [--prune] [--yes] [--skip-routers] [--replace-app <app>]` | Aplica el plan. Idempotente. |
| `hola logs [-f] [--source lambda\|run\|glue] [--tail 100] [--since 10m] [--grep re] [--request-id id]` | Logs del logger del proyecto (`logger-<uuid>` para `project-<uuid>`; con un instantlogs anterior a los ids cortos reintenta con `logger-project-<project_id>`). `--json` da un evento JSON por línea. |
| `hola pull [--dir .] [--force] [--skip-routers]` | Exporta el proyecto: lambdas (código + entradas), bases de datos, colecciones e índices, la web estática (configuración, cabeceras y ficheros), buckets, colas, colecciones de KVNode, contenedores (`tag:`) `config` y nombres de secretos del proyecto a `hola.yaml`. |
| `hola secrets set NOMBRE [--from-env VAR]`, `list`, `unset NOMBRE` | Guarda (por stdin o desde una variable), lista (presente/falta) o borra los secretos del proyecto en Glue. Nunca imprime valores. |
| `hola open` | Imprime la URL del proyecto (primer host verificado). |
| `hola dev [--port-base 18000] [--platform-bin dir] [--once] [--prune] [--no-watch]` | Nube local: arranca la plataforma, despliega `hola.yaml` en el entorno `dev` y redespliega al guardar (ver [Nube local](#nube-local-hola-dev)). |
| `hola dev install [--src dir] [--bin dir]` | Compila los binarios de la plataforma desde `$HOLA_SRC`. |
| `hola mcp` | Servidor MCP por stdio para agentes de IA (ver [Servidor MCP](#servidor-mcp)). |
| `hola docs` | Imprime la guía para agentes de IA ([`AGENTS.md`](AGENTS.md)). |
| `hola version` | Versión. |

### Login en el navegador

```
$ hola login
Your browser is opening this page to authorize this terminal on hola.cloud:

  https://auth.hola.cloud/device#code=BCDF-GHJK

It must show this code:

  BCDF-GHJK
```

- El código caduca en 10 minutos y sirve una vez. Autoriza solo si acabas de
  ejecutar tú la orden y el código es el mismo.
- La key se llama `hola CLI · <equipo>` y está con las demás API keys del
  proyecto: bórrala allí para quitarle el acceso a ese equipo, o ejecuta
  `hola logout` en él.
- Hay una key por equipo y proyecto. Si el equipo ya tiene una que funciona no
  se crea otra, y si la carpeta ya tiene proyecto ni se abre el navegador.
  `--browser` elige otro proyecto; `--new-key` crea una key nueva y revoca la
  anterior de este equipo. Sin red no se da por inválida ninguna key.
- Por SSH (o sin pantalla) no abre el navegador: abre tú la página en cualquier
  dispositivo. La página avisa de que la petición viene de otra red.
- Si se corta la red, sigue intentándolo. Con Ctrl+C cancela la petición (salida
  130).
- Con `--json`, un evento por línea: `authorize` (URL y código), `notice`,
  `logged_in` o `created`, y `error` (`code`, `message`, `hint`).
- En CI (variable `CI`) nunca espera a una persona: falla con
  `missing_credentials` si no hay key. `--browser` lo fuerza.
- Una plataforma anterior no lo tiene (`device_login_unavailable`): en un
  terminal pide la API key como antes.

### `hola logout`

Cierra solo el proyecto de la carpeta (el de `hola.yaml` o el de `hola login`).
Si la carpeta no tiene proyecto no cierra nada y lo dice. `--project-id` cierra
otro y `--all`, todos los del dominio.

Revoca en la plataforma las keys que creó `hola login` en el navegador y las
borra del equipo. Sin conexión solo las borra y avisa de que siguen activas y
de dónde revocarlas (`still_active` con `--json`). Una key que escribiste tú solo
se borra del equipo (`kept`): puede estar en uso en otro sitio. Una key solo
puede revocarse a sí misma.

### Carpetas y proyectos

`hola login` asocia al proyecto la carpeta de `hola.yaml` o, si no hay, la
actual. Las subcarpetas lo heredan y gana la más cercana; los enlaces simbólicos
se resuelven. Nunca se asocian tu directorio personal, sus padres ni `/`.
Orden para decidir dominio y proyecto:

1. Flags, `HOLA_API_KEY`/`HOLA_API_SECRET` y `HOLA_DOMAIN`.
2. `hola.yaml` (y `HOLA_PROJECT_ID` si no tiene `project_id`). Si no coincide con
   la carpeta gana `hola.yaml`, con un aviso.
3. La carpeta asociada más cercana.
4. El último `hola login` del dominio.

`plan`, `deploy` y `whoami` dicen el proyecto y de dónde sale (`project_source`:
`hola.yaml`, `HOLA_PROJECT_ID`, `HOLA_API_KEY`, `folder` o `default`).

`credentials.json` guarda solo un puntero, nunca otra copia de la key:

```json
"directories": { "/home/ana/tienda": { "domain": "hola.cloud", "project_id": "project-..." } }
```

Los ficheros anteriores siguen valiendo. Una versión anterior de `hola` lee el
nuevo, pero al guardarlo (`login`, `logout`) pierde `directories` y la marca de
las keys creadas en el navegador: repite `hola login`; `hola logout` ya no las
revocará.

### `plan` y `deploy`

Orden de aplicación: bases de datos → colecciones → índices → bucket →
ficheros estáticos → buckets → colas → colecciones de KVNode → config y secretos del proyecto → lambdas →
secretos antiguos de run (huérfanos) → contenedores → routers. Acciones del plan: `create`, `update`, `delete`,
`noop`, `orphan`, `missing` (secreto sin valor) y `skip` (schedules,
`--skip-routers`, y colas, KVNode y contenedores en `hola dev`).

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

  - un router `container` por contenedor con `path` (`config.service` = su
    nombre). Los routers `container` de servicios que no están en el
    manifiesto no son de `hola` y se conservan. Si el manifiesto no tiene
    `static` ni lambdas (y ningún contenedor suyo ocupa una de sus rutas), los
    routers `lambda`/`static` tampoco son de `hola`, salvo con `--prune`.

  **Las rutas de los huérfanos se conservan sin `--prune`**: el router `static`
  si el manifiesto no tiene `static` (mientras exista su bucket) y las rutas de
  las lambdas que no están en el manifiesto y que se sirven ahora. Una ruta
  sigue porque un recurso que existe la necesita: la ruta antigua de una lambda
  o de `static.path` que ha cambiado desaparece. Si el manifiesto usa la misma
  ruta, gana el manifiesto. Con `--prune` se dejan de servir todas, también la
  web cuyo bucket no se borra por tener ficheros: los ficheros siguen ahí y
  vuelve al declarar `static`.

  El plan lista las rutas que se conservan para huérfanos y las que dejan de
  servirse (`routes.kept` y `routes.removed` en `--json`, cada una con `type`,
  `path`, `hosts`, `for` y `reason`).

  Se usan **todos los hosts verificados** del proyecto, salvo donde un router
  que no es de `hola` (p. ej. `proxy`) ya sirve la misma ruta. Los routers que
  no son de `hola` se conservan tal cual. Los dominios propios se añaden y
  verifican en la consola.
- **Huérfanos** (`orphan`): recursos del proyecto que no están en el
  manifiesto (bases de datos, colecciones e índices de las bases gestionadas,
  ficheros del bucket, lambdas; con las claves `buckets`/`queues`/`kv`/`containers`,
  también buckets, colas, colecciones de KVNode y servicios de run; con `config`/`secrets`, claves y secretos del
  proyecto en Glue; secretos antiguos por contenedor de run). Solo se borran
  con `--prune` (los buckets, colas y colecciones de KVNode con datos nunca; los
  contenedores se detienen). Sin terminal, borrar o dejar de servir rutas con
  `--prune` exige además `--yes`.
- La API key **debe ser del proyecto del entorno** (`project_mismatch` si no):
  así una key equivocada nunca despliega en otro proyecto.
- **El proyecto tiene otra app** (`app_mismatch`): cada deploy guarda en el
  proyecto el `project:` del manifiesto. Si el último desplegado era otro, el
  plan lo avisa al principio (`app.mismatch` en `--json`) y `deploy` exige
  `--replace-app <app desplegada>`, también con `--yes`. Al renombrar
  `project:` hay que pasarlo una vez.
- En un terminal y sin `--yes`, `deploy` pide confirmación si hay cambios.

Si Glue no acepta la API key en la API de proyectos (instalaciones anteriores a
las rutas F4), `plan`/`deploy` fallan con `routers_unavailable`; con
`--skip-routers` se despliega todo lo demás sin tocar los routers.

### `pull`

- Sustituye los ids por marcadores (`${db.main}`, `${bucket.site}`), así que
  el código exportado se puede volver a desplegar en otro entorno. Un fichero
  local cuyo código, con sus marcadores (también `${config.X}` y `${env}`)
  rellenados, es el de la plataforma se deja como está.
- Contenedores: `tag:` con el tag desplegado, `port`, `cpu`, `memory`,
  `path` (de su router) y `env` (sin las claves que ya están en `config` con
  el mismo valor). Si el contenedor ya está en `hola.yaml` se conserva su
  `build`/`image`, y los marcadores de su `env` si dan el mismo valor. Los
  secretos se exportan solo por nombre.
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
   instantlogs-saas, lambdas y files (los contenedores de `run` todavía no:
   el plan los lista como `skip` y despliega todo lo demás, sin su router;
   tampoco Queues ni KVNode).
2. La primera vez siembra un usuario de desarrollo (el login de desarrollo de
   Glue), el proyecto, una API key del proyecto y el host verificado
   `<proyecto>.localhost`.
3. Despliega `hola.yaml` en el entorno **`dev`** con el mismo código que
   `hola deploy`. No hace falta declarar `dev` en el manifiesto, ni un
   `project_id`: vale el `hola.yaml` recién salido de `hola init`.
4. Vigila el manifiesto, el directorio estático y los ficheros de las
   lambdas (también los de `include`), y redespliega en cuanto dejan de cambiar (300 ms). Imprime qué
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
| `secrets.key` (0600) | clave de cifrado de los secretos de proyecto de la Glue local (`SECRETS_KEYFILE`) |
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
| `HOLA_PROJECT_ID` | Proyecto de los entornos sin `project_id` (elige su key guardada; sin ella, el de la API key). |
| `HOLA_DOMAIN` | Dominio de la plataforma (sustituye al del manifiesto; para pruebas locales). |
| `HOLA_PLATFORM_SCHEME` | `https` (por defecto) o `http`. |
| `HOLA_PLATFORM_PORT` | Puerto de Glue (por defecto, ninguno). |
| `HOLA_CONFIG_DIR` | Directorio de configuración (por defecto `$XDG_CONFIG_HOME/hola` o `~/.config/hola`). |
| `HOLA_DOCKER` | Binario de Docker para `build`/`image` (por defecto `docker`). |
| `HOLA_DEV_BIN` | Directorio de los binarios de la plataforma para `hola dev` (y destino de `hola dev install`). |
| `HOLA_SRC` | Copia de los repositorios de la plataforma para `hola dev install`. |

Los servicios se llaman a través de Glue en `<servicio>.<dominio>`:
`projects`, `lambda`, `inceptiondb`, `files`, `queues`, `kvnode`, `instantlogs` y `run`, con las
cabeceras `Api-Key`/`Api-Secret` (el registry `run.<dominio>/v2`, con la
misma key como HTTP Basic).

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
- [`tablon`](examples/tablon): página estática, una lambda que lee `config`
  y `${bucket.tablon-adjuntos}`, un bucket extra y un contenedor Go
  (`build: notas/`, en `/notas`) con `config`, `env` y el secreto
  `ADMIN_TOKEN` (`hola secrets set ADMIN_TOKEN` antes del primer deploy).

```sh
cd examples/secuenciador
# pon el project_id de tu proyecto en hola.yaml
hola deploy --env staging
hola open --env staging
```

## Uso por agentes de IA

- Usa siempre `--json`: un único documento JSON en stdout por comando (`logs`,
  el login en el navegador y `projects create`: un evento JSON por línea).
- Errores: `{"code", "message", "hint"}` en stdout con `--json` (en stderr sin
  `--json`), más `status`, `service` y `request` si vienen de la plataforma.
  `deploy --json` que falla a mitad devuelve `{"ok": false, "applied": [...],
  "error": {...}}`.
- Códigos de salida:

  | Código | Significado |
  |---|---|
  | 0 | bien |
  | 1 | error de la plataforma o inesperado (`routers_unavailable`, conflictos de `pull`...) |
  | 2 | uso incorrecto o manifiesto no válido (`usage`, `invalid_manifest`, `invalid_template`, `unknown_env`, `missing_secrets`, `plan_limit`, `unknown_secret`) |
  | 3 | credenciales (`missing_credentials`, `unauthenticated`, `forbidden`, `project_mismatch`, `access_denied`, `expired_token`, `device_login_unavailable`, `person_required`) |
  | 4 | hace falta confirmación (`confirmation_required`: añade `--yes`; `app_mismatch`: `--replace-app <app>`) |
  | 5 | la plataforma no responde (`network_error`, `dns_error`) |
  | 10 | `plan --exit-code` con cambios pendientes |
  | 130 | login interrumpido con Ctrl+C (`interrupted`) |

- Flujo recomendado: `hola validate --json` → `hola plan --json` (revisa
  `changes[].action`, `summary`, `routes`, `limits`, `warnings`) → `hola deploy --json` →
  `hola plan --exit-code` debe salir con 0.
- Sin terminal no hay preguntas: `deploy` aplica directamente y solo exige
  `--yes` si el plan borra algo (o deja de servir rutas con `--prune`).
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
| `hola_resources {env?}` | Lambdas (nombre, método, ruta), bases de datos con colecciones e índices, buckets, colas (`queues`), colecciones de KVNode (`kv`), claves de config y nombres de secretos del proyecto (`config_keys`, `secrets`), contenedores (estado, tag, claves de `env` y nombres de secretos antiguos de run, nunca valores), routers y hosts. |
| `hola_db_find {env?, database, collection, filter?, limit?}` | Consulta de solo lectura de una colección (1 documento por defecto, 200 como mucho). `filter` es un filtro (`{"name": "Ana"}`) o un cuerpo de `find` de inceptiondb (`{"index": "by-id", "value": "x"}`). |
| `hola_pull {dir, env?, force?, skip_routers?}` | `hola pull --dir`. |

Todas aceptan `dir` (directorio de `hola.yaml`; por defecto, el de trabajo);
en `hola_pull` es obligatorio.

Recursos: `hola://manifest` (el `hola.yaml`) y `hola://docs` (la guía para
agentes, [`AGENTS.md`](AGENTS.md), que también imprime `hola docs`).

Seguridad:

- `dir` es relativo al directorio de trabajo del servidor y tiene que quedar
  dentro (se rechazan las rutas absolutas de fuera, `..` y los enlaces
  simbólicos que salen). Las rutas del manifiesto (`static.dir`, `file` e
  `include` de las lambdas) también: ninguna herramienta lee o escribe fuera
  (`path_outside_root`). Solo `hola_pull` escribe, y solo en `dir`.
- Las credenciales salen de `HOLA_API_KEY`/`HOLA_API_SECRET` o de
  `hola login`, como en la CLI, y nunca aparecen en las respuestas.
- `hola_deploy` sin `confirm: true` no hace nada (`confirmation_required`).
  Con `prune` borra los huérfanos del plan: el agente debe usarlo solo si se
  lo piden.
- Los routers que no son de `hola` (`proxy`...) se listan sin `config` ni
  cabeceras.
- No hay herramienta para iniciar sesión ni crear proyectos: con qué proyecto
  trabaja el servidor lo decide una persona, que ejecuta `hola login` (o el
  agente lo ejecuta en segundo plano y le pasa la URL y el código) y lo aprueba
  en el navegador. El servidor usa la key nueva sin reiniciarse.
- No hay herramienta para guardar secretos: los valores nunca pasan por el
  agente. Si el plan tiene `missing`, el usuario ejecuta `hola secrets set
  NOMBRE` en su terminal.

## Desarrollo

```sh
go vet ./...
go test ./...
$(go env GOROOT)/bin/gofmt -l .
# nube local con los binarios de verdad (puertos 18200-18209)
HOLA_DEV_IT=1 HOLA_DEV_BIN=<dir> go test -run TestDevIntegration ./internal/cli/
```

Paquetes: `cmd/hola` (main), `hola` (raíz: `AGENTS.md` embebido),
`internal/image` (contexto de build, `docker save` → registry de run),
`internal/cli` (comandos, salida y servidor MCP),
`internal/manifest` (hola.yaml, validación, plantillas), `internal/platform`
(clientes de los servicios y errores), `internal/plan` (estado, diff y
routers), `internal/deploy` (entorno, credenciales y comprobación de
identidad), `internal/pull`, `internal/credentials`, `internal/devcloud` (la nube local
de `hola dev`: puertos, arranque y parada de servicios, siembra, vigilancia de
ficheros) e `internal/fakeplatform` (plataforma en memoria para los tests).
