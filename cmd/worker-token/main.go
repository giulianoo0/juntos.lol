// Command worker-token mints a one-shot enrollment token for one new worker:
// it goes in that worker's SS_WORKER_ENROLLMENT_TOKEN, enrolls it once and
// is spent. Only its hash is stored.
//
//	docker compose exec app /bin/worker-token [-ttl 24h]
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"time"

	"github.com/giulianoo0/ss/internal/db"
	"github.com/giulianoo0/ss/internal/worker"
)

func main() {
	ttl := flag.Duration("ttl", 24*time.Hour, "how long the token stays good if unused")
	flag.Parse()
	databaseURL := os.Getenv("DATABASE_URL")
	if databaseURL == "" {
		log.Fatal("DATABASE_URL is required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	pool, err := db.Open(ctx, databaseURL)
	if err != nil {
		log.Fatal(err)
	}
	defer pool.Close()
	token, hash := worker.NewEnrollmentToken()
	expires := time.Now().Add(*ttl)
	if err := worker.NewPGEnrollments(pool).AddToken(ctx, hash, expires); err != nil {
		log.Fatal(err)
	}
	fmt.Println(token)
	fmt.Fprintf(os.Stderr, "good once, until %s\n", expires.UTC().Format(time.RFC3339))
}
