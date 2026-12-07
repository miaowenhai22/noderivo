//go:build linux

package collector

import (
	"archive/tar"
	"context"
	"encoding/base64"
	"fmt"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
)

func TestSwarmConfigReadUsesExplicitTraefikFiles(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "docker.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	dynamic := []byte("http:\n  routers:\n    api:\n      rule: Host(`api.example.com`)\n")
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/services/service-id":
			fmt.Fprint(w, `{"Spec":{"TaskTemplate":{"ContainerSpec":{"Configs":[{"ConfigID":"dynamic-id","File":{"Name":"/etc/traefik/dynamic.yml"}},{"ConfigID":"secret-id","File":{"Name":"/run/secrets/private.key"}}]}}}}`)
		case "/configs/dynamic-id":
			fmt.Fprintf(w, `{"Spec":{"Data":%q}}`, base64.StdEncoding.EncodeToString(dynamic))
		case "/configs/secret-id":
			t.Error("private key config was requested")
			http.NotFound(w, r)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			http.NotFound(w, r)
		}
	})}
	go server.Serve(listener)
	defer server.Shutdown(context.Background())
	got, err := swarmTraefikConfigs(dockerReadClient(socket), "service-id")
	if err != nil || string(got["/etc/traefik/dynamic.yml"]) != string(dynamic) || len(got) != 1 {
		t.Fatalf("configs=%v err=%v", got, err)
	}
}

func TestDockerConfigFileReadsOnlyRequestedRegularFile(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "docker.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/containers/abc/archive" || r.URL.Query().Get("path") != "/etc/nginx/nginx.conf" {
			t.Errorf("unexpected archive target %s", r.URL.String())
			http.NotFound(w, r)
			return
		}
		writer := tar.NewWriter(w)
		data := []byte("server { listen 443 ssl; server_name api.example.com; }")
		writer.WriteHeader(&tar.Header{Name: "nginx.conf", Mode: 0644, Size: int64(len(data))})
		_, _ = writer.Write(data)
		_ = writer.Close()
	})}
	go server.Serve(listener)
	defer server.Shutdown(context.Background())
	data, err := dockerConfigFile(dockerReadClient(socket), "abc", "/etc/nginx/nginx.conf")
	if err != nil || !strings.Contains(string(data), "api.example.com") {
		t.Fatalf("config=%q err=%v", data, err)
	}
}

func TestDockerNginxUsesOnlyIncludedConfig(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "docker.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		configPath := r.URL.Query().Get("path")
		if configPath != "/etc/nginx/nginx.conf" {
			t.Errorf("unreferenced config requested: %s", configPath)
			http.NotFound(w, r)
			return
		}
		data := []byte("http { server { listen 443 ssl; server_name api.example.com; } }")
		writer := tar.NewWriter(w)
		writer.WriteHeader(&tar.Header{Name: "nginx.conf", Mode: 0644, Size: int64(len(data))})
		writer.Write(data)
		writer.Close()
	})}
	go server.Serve(listener)
	defer server.Shutdown(context.Background())
	routes, status, errCode := dockerNginxRoutes(dockerReadClient(socket), "abc", "")
	if status != "complete" || errCode != "" || len(routes) != 1 || routes[0].Hostname != "api.example.com" {
		t.Fatalf("routes=%#v status=%s err=%s", routes, status, errCode)
	}
}
