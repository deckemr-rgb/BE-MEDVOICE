// Command healthcheck memeriksa kesiapan server untuk HEALTHCHECK container. Image akhir distroless (tanpa shell dan
// curl), jadi pemeriksaannya berupa binari kecil ini: exit 0 bila GET /readyz menjawab 200, selain itu exit 1.
//
//	/app/healthcheck                      # memeriksa http://127.0.0.1:<port dari HTTP_ADDR>/readyz
//	/app/healthcheck http://host:8080/x   # URL lain
package main

import (
	"fmt"
	"net"
	"net/http"
	"os"
	"strings"
	"time"
)

// target menentukan URL yang diperiksa: argumen pertama, atau /readyz di port HTTP_ADDR (bawaan :8080).
func target(args []string, httpAddr string) string {
	if len(args) > 0 {
		return args[0]
	}
	if httpAddr == "" {
		httpAddr = ":8080"
	}
	host, port, err := net.SplitHostPort(httpAddr)
	if err != nil {
		port = strings.TrimPrefix(httpAddr, ":")
		host = ""
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, port) + "/readyz"
}

func main() {
	url := target(os.Args[1:], os.Getenv("HTTP_ADDR"))
	client := http.Client{Timeout: 3 * time.Second}
	resp, err := client.Get(url)
	if err != nil {
		fmt.Fprintln(os.Stderr, "healthcheck:", err)
		os.Exit(1)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		fmt.Fprintf(os.Stderr, "healthcheck: %s menjawab %d\n", url, resp.StatusCode)
		os.Exit(1)
	}
}
