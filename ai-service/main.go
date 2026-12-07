package main

import (
	"log"
	"net/http"
	"os"
	"time"
)

func main() {
	s := newService(
		os.Getenv("AI_SERVICE_TOKEN"),
		os.Getenv("LLM_BASE_URL"),
		os.Getenv("LLM_MODEL"),
		os.Getenv("LLM_API_KEY"),
		os.Getenv("LLM_PRICING_JSON"),
		os.Getenv("ALLOW_LOCAL_LLM") == "true",
	)
	server := &http.Server{
		Addr:              ":8000",
		Handler:           s.routes(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      105 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	log.Fatal(server.ListenAndServe())
}
