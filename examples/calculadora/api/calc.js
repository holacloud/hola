// POST /api/calc  {"a": number, "op": "+"|"-"|"*"|"/", "b": number} -> {"result": number}
function reply(status, data) {
  setHeader("Content-Type", "application/json; charset=utf-8");
  writeStatus(status);
  write(JSON.stringify(data));
}

var input;
try {
  input = JSON.parse(body() || "{}");
} catch (e) {
  input = null;
}

var ops = {
  "+": function (a, b) { return a + b; },
  "-": function (a, b) { return a - b; },
  "*": function (a, b) { return a * b; },
  "/": function (a, b) { return a / b; },
};

if (!input || typeof input.a !== "number" || typeof input.b !== "number" || !isFinite(input.a) || !isFinite(input.b)) {
  reply(400, { error: "a y b deben ser números" });
} else if (!ops[input.op]) {
  reply(400, { error: "Operación no soportada" });
} else if (input.op === "/" && input.b === 0) {
  console.warn("division by zero: " + input.a + " / 0");
  reply(400, { error: "No se puede dividir entre cero" });
} else {
  // round away binary noise (0.1 + 0.2) without losing real precision
  var result = parseFloat(ops[input.op](input.a, input.b).toPrecision(15));
  console.log("calc " + input.a + " " + input.op + " " + input.b + " = " + result);
  reply(200, { result: result });
}
