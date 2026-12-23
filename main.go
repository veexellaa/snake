package main

import (
	_ "embed"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"sort"
	"strings"
	"time"
)

//go:embed index.html
var page []byte

type screen struct {
	Name, Notice string
	ID, Master   int32
	Config       config
	Games        []listing
	Players      []*player
	Foods        []cell
	Active       bool
}

func (n *node) view() screen {
	v := screen{Name: n.name, Notice: n.notice, ID: n.id, Master: n.master, Config: n.cfg}
	for _, g := range n.games {
		v.Games = append(v.Games, g)
	}
	sort.Slice(v.Games, func(i, j int) bool {
		a, b := v.Games[i], v.Games[j]
		if a.Name != b.Name {
			return a.Name < b.Name
		}
		return a.Endpoint.Compare(b.Endpoint) < 0
	})
	if n.b != nil {
		v.Active = true
		for _, q := range n.b.Players {
			v.Players = append(v.Players, q)
		}
		sort.Slice(v.Players, func(i, j int) bool { return v.Players[i].ID < v.Players[j].ID })
		for c := range n.b.FoodCells {
			v.Foods = append(v.Foods, c)
		}
	}
	return v
}
func main() {
	port := flag.Int("port", 0, "Порт локального интерфейса (0 — автоматически)")
	flag.Parse()
	n, e := openNode()
	if e != nil {
		log.Fatal(e)
	}
	l, e := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", *port))
	if e != nil {
		log.Fatal(e)
	}
	url := "http://" + l.Addr().String()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write(page)
	})
	mux.HandleFunc("GET /state", func(w http.ResponseWriter, r *http.Request) {
		n.Lock()
		data, e := json.Marshal(n.view())
		n.Unlock()
		if e != nil {
			http.Error(w, e.Error(), 500)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "application/json")
		w.Write(data)
	})
	mux.HandleFunc("POST /action", func(w http.ResponseWriter, r *http.Request) {
		if r.Host != l.Addr().String() || (r.Header.Get("Origin") != "" && r.Header.Get("Origin") != url) || !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
			http.Error(w, "Недопустимый источник", 403)
			return
		}
		var c command
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 2048)).Decode(&c) != nil {
			http.Error(w, "Некорректная команда", 400)
			return
		}
		n.Lock()
		e := n.action(c)
		n.Unlock()
		if e != nil {
			http.Error(w, e.Error(), 400)
			return
		}
		w.WriteHeader(204)
	})
	fmt.Println("Откройте в браузере", url)
	log.Fatal((&http.Server{Handler: mux, ReadHeaderTimeout: 3 * time.Second, IdleTimeout: 10 * time.Second}).Serve(l))
}
