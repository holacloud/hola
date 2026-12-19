// notas: API de notas en memoria para el ejemplo tablon de hola.
//
//	GET    /notas         lista de notas (JSON)
//	POST   /notas         {"texto": "..."} añade una nota
//	DELETE /notas         borra todas; exige Authorization: Bearer $ADMIN_TOKEN
//
// Recibe la configuración por variables de entorno: MAX_NOTAS y TITULO
// (config: de hola.yaml), LOG_PREFIX (env del contenedor), ADMIN_TOKEN
// (secreto) y PORT (run).
package main

import (
	"crypto/subtle"
	"encoding/json"
	"log"
	"net/http"
	"os"
	"strconv"
	"sync"
)

type nota struct {
	Texto string `json:"texto"`
}

func main() {
	max, _ := strconv.Atoi(os.Getenv("MAX_NOTAS"))
	if max <= 0 {
		max = 50
	}
	log.SetPrefix(os.Getenv("LOG_PREFIX"))
	admin := os.Getenv("ADMIN_TOKEN")
	var mu sync.Mutex
	notas := []nota{}

	http.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		mu.Lock()
		defer mu.Unlock()
		switch r.Method {
		case http.MethodGet:
			json.NewEncoder(w).Encode(map[string]any{"titulo": os.Getenv("TITULO"), "notas": notas})
		case http.MethodPost:
			var n nota
			if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&n) != nil || n.Texto == "" {
				http.Error(w, `{"error":"texto requerido"}`, http.StatusBadRequest)
				return
			}
			if len(notas) >= max {
				notas = notas[1:]
			}
			notas = append(notas, n)
			log.Printf("nota añadida (%d)", len(notas))
			w.WriteHeader(http.StatusCreated)
			json.NewEncoder(w).Encode(n)
		case http.MethodDelete:
			want := "Bearer " + admin
			if admin == "" || subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte(want)) != 1 {
				http.Error(w, `{"error":"no autorizado"}`, http.StatusUnauthorized)
				return
			}
			notas = []nota{}
			log.Print("notas borradas")
			w.WriteHeader(http.StatusNoContent)
		default:
			http.Error(w, `{"error":"método no permitido"}`, http.StatusMethodNotAllowed)
		}
	})
	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}
	log.Fatal(http.ListenAndServe(":"+port, nil))
}
