// GET /api/patterns/{id} -> 200 {id, name, bpm, swing, grid, muted} | 404
var DB = "${db.main}";

function reply(status, data) {
  setHeader("Content-Type", "application/json; charset=utf-8");
  writeStatus(status);
  write(JSON.stringify(data));
}

var id = param("id");
if (!/^[a-f0-9]{10}$/.test(id)) {
  reply(400, { error: "id no válido" });
} else {
  var r = hola.fetch("inceptiondb", "/v1/databases/" + DB + "/collections/patterns:find", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ index: "by-id", value: id }),
  });
  var doc = null;
  if (!r.error && r.statusCode === 200) {
    try { doc = JSON.parse(String(r.body).split("\n")[0] || "null"); } catch (e) { doc = null; }
  }
  if (r.error || (r.statusCode !== 200 && r.statusCode !== 204 && r.statusCode !== 404)) {
    console.error("load failed: " + (r.error || r.statusCode + " " + r.body));
    reply(502, { error: "No se pudo cargar el ritmo" });
  } else if (!doc || doc.id !== id) {
    reply(404, { error: "Ese ritmo no existe" });
  } else {
    reply(200, { id: doc.id, name: doc.name, bpm: doc.bpm, swing: doc.swing, grid: doc.grid, muted: doc.muted || [] });
  }
}
