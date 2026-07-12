package main

import (
	"flag"
	"fmt"
	"log"
	"net"
	"os"

	"xbox-code-tool/internal/web"
)

func main() {
	port := flag.Int("port", 8080, "HTTP server port")
	flag.Parse()

	root, err := os.Getwd()
	if err != nil {
		log.Fatalf("failed to get working directory: %v", err)
	}

	srv := web.NewServer(root, *port)
	ln, err := net.Listen("tcp", fmt.Sprintf(":%d", *port))
	if err != nil {
		log.Fatalf("failed to listen on :%d: %v", *port, err)
	}

	fmt.Printf("  Dashboard: http://localhost:%d\n", *port)
	fmt.Println("  Press Ctrl+C to stop")
	if err := srv.Serve(ln); err != nil {
		log.Fatal(err)
	}
}
