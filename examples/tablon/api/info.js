// GET /api/info -> título y límites del tablón (de config:) y el bucket de adjuntos
setHeader("Content-Type", "application/json; charset=utf-8");
write(JSON.stringify({
  titulo: "${config.TITULO}",
  max_notas: parseInt("${config.MAX_NOTAS}", 10),
  adjuntos: "${bucket.tablon-adjuntos}",
  entorno: "${env}",
}));
