// POST /api/patterns  {name, bpm, swing, grid[8][16], muted[8]} -> 201 {id}
// Stores the pattern in the project's own database with hola.fetch (a
// workload credential of this project: no API keys in the code).
var DB = "${db.main}";
var TRACKS = 8, STEPS = 16;

function reply(status, data) {
  setHeader("Content-Type", "application/json; charset=utf-8");
  writeStatus(status);
  write(JSON.stringify(data));
}

function validGrid(g) {
  if (!Array.isArray(g) || g.length !== TRACKS) return false;
  for (var r = 0; r < TRACKS; r++) {
    if (!Array.isArray(g[r]) || g[r].length !== STEPS) return false;
    for (var s = 0; s < STEPS; s++) if (g[r][s] !== 0 && g[r][s] !== 1) return false;
  }
  return true;
}

var input;
try { input = JSON.parse(body() || "{}"); } catch (e) { input = null; }

if (!input || !validGrid(input.grid)) {
  reply(400, { error: "grid debe ser una matriz de 8x16 con 0 y 1" });
} else if (typeof input.bpm !== "number" || input.bpm < 40 || input.bpm > 240) {
  reply(400, { error: "bpm debe estar entre 40 y 240" });
} else {
  var doc = {
    id: uuid().replace(/-/g, "").slice(0, 10),
    name: String(input.name || "").slice(0, 60),
    bpm: Math.round(input.bpm),
    swing: Math.max(0, Math.min(60, Math.round(Number(input.swing) || 0))),
    grid: input.grid,
    muted: Array.isArray(input.muted) ? input.muted.slice(0, TRACKS).map(function (v) { return !!v; }) : [],
    created_at: new Date().toISOString(),
  };
  var r = hola.fetch("inceptiondb", "/v1/databases/" + DB + "/collections/patterns:insert", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(doc),
  });
  if (r.error || r.statusCode >= 300) {
    console.error("save failed: " + (r.error || r.statusCode + " " + r.body));
    reply(502, { error: "No se pudo guardar el ritmo" });
  } else {
    console.log("pattern saved " + doc.id + " (" + doc.bpm + " bpm) " + doc.name);
    reply(201, { id: doc.id });
  }
}
