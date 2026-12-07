package main

import (
	"context"
	"fmt"
	"github.com/miaonex/noderivo/internal/gateway"
	"github.com/miaonex/noderivo/server/internal/httpapi"
	"log"
	"net/http"
	"os"
	"time"
)

var version = "0.1.0-dev"

func main() {
	if len(os.Args) == 2 && os.Args[1] == "--version" {
		fmt.Println("noderivo-gateway", version)
		return
	}
	key := os.Getenv("NODERIVO_GATEWAY_KEY")
	if len(key) < 32 {
		log.Fatal("NODERIVO_GATEWAY_KEY must contain at least 32 characters")
	}
	addr := os.Getenv("NODERIVO_GATEWAY_LISTEN")
	if addr == "" {
		addr = "127.0.0.1:8090"
	}
	handler := gateway.NewHandler(key)
	if zone := os.Getenv("NODERIVO_ACCESS_ZONE"); zone != "" {
		var err error
		handler, err = httpapi.NewBrowserGateway(context.Background(), os.Getenv("NODERIVO_CONTROLLER_ORIGIN"), os.Getenv("NODERIVO_CONSOLE_ORIGIN"), zone, os.Getenv("NODERIVO_RELAY_ORIGIN"), key, handler)
		if err != nil {
			log.Fatal(err)
		}
	}
	srv := http.Server{Addr: addr, Handler: handler, ReadHeaderTimeout: 5 * time.Second}
	log.Fatal(srv.ListenAndServe())
}
