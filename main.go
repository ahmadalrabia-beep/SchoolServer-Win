package main

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"html/template"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

//go:embed ui.html
var uiHTML string

type Room struct {
	ID        int    `json:"id"`
	Name      string `json:"name"`
	DeviceIP  string `json:"device_ip"`
	Mode      string `json:"mode"`
	Content   string `json:"content"`
	LastSeen  int64  `json:"last_seen"`
	UpdatedAt int64  `json:"updated_at"`
}

var (
	rooms      = map[int]*Room{}
	mu         sync.RWMutex
	localIP    = "127.0.0.1"
	streamMu   sync.RWMutex
	clients    = make(map[chan []byte]bool)
	initHeader []byte
)

func getIP() string {
	addrs, _ := net.InterfaceAddrs()
	for _, a := range addrs {
		if ip, ok := a.(*net.IPNet); ok && !ip.IP.IsLoopback() && ip.IP.To4() != nil {
			s := ip.IP.String()
			if !strings.HasPrefix(s, "172.") { return s }
		}
	}
	return "127.0.0.1"
}

func save() {
	b, _ := json.MarshalIndent(rooms, "", "  ")
	_ = os.WriteFile("school_data.json", b, 0644)
}

func main() {
	os.MkdirAll("uploads", 0755)
	if b, err := os.ReadFile("school_data.json"); err == nil { _ = json.Unmarshal(b, &rooms) }
	localIP = getIP()

	http.Handle("/uploads/", http.StripPrefix("/uploads/", http.FileServer(http.Dir("uploads"))))
	http.Handle("/school/uploads/", http.StripPrefix("/school/uploads/", http.FileServer(http.Dir("uploads"))))
	http.HandleFunc("/display.php", apiDisplay)
	http.HandleFunc("/school/display.php", apiDisplay)
	http.HandleFunc("/push_stream", handlePushStream)
	http.HandleFunc("/live_stream", handleLiveStream)
	http.HandleFunc("/", webAdmin)
	http.HandleFunc("/admin.php", webAdmin)
	http.HandleFunc("/school/admin.php", webAdmin)

	go func() {
		time.Sleep(1 * time.Second)
		_ = exec.Command("rundll32", "url.dll,FileProtocolHandler", "http://localhost/admin.php").Start()
	}()
	if err := http.ListenAndServe(":80", nil); err != nil {
		_ = exec.Command("rundll32", "url.dll,FileProtocolHandler", "http://localhost:8080/admin.php").Start()
		_ = http.ListenAndServe(":8080", nil)
	}
}

// استقبال البث المباشر من تطبيق الجوال أو OBS
func handlePushStream(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("reset") == "1" {
		streamMu.Lock()
		initHeader = nil
		streamMu.Unlock()
	}
	buf := make([]byte, 32*1024)
	first := true
	for {
		n, err := r.Body.Read(buf)
		if n > 0 {
			chunk := make([]byte, n)
			copy(chunk, buf[:n])
			streamMu.Lock()
			if first && initHeader == nil {
				initHeader = chunk
				first = false
			}
			for ch := range clients {
				select {
				case ch <- chunk:
				default:
				}
			}
			streamMu.Unlock()
		}
		if err != nil {
			break
		}
	}
}

// إرسال البث المباشر لجميع شاشات الفصول المتصلة
func handleLiveStream(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "video/mp2t")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	flusher, ok := w.(http.Flusher)
	if !ok { return }

	ch := make(chan []byte, 64)
	streamMu.Lock()
	if initHeader != nil {
		_, _ = w.Write(initHeader)
		flusher.Flush()
	}
	clients[ch] = true
	streamMu.Unlock()

	defer func() {
		streamMu.Lock()
		delete(clients, ch)
		close(ch)
		streamMu.Unlock()
	}()

	for {
		select {
		case <-r.Context().Done():
			return
		case data := <-ch:
			if _, err := w.Write(data); err != nil { return }
			flusher.Flush()
		}
	}
}

func apiDisplay(w http.ResponseWriter, r *http.Request) {
	cid, _ := strconv.Atoi(r.URL.Query().Get("class"))
	if cid <= 0 { cid = 1 }
	cip := strings.Split(r.RemoteAddr, ":")[0]
	mu.Lock()
	c, ok := rooms[cid]
	if !ok {
		c = &Room{ID: cid, Name: fmt.Sprintf("شاشة (%d)", cid), DeviceIP: cip, Mode: "idle", LastSeen: time.Now().Unix(), UpdatedAt: time.Now().Unix()}
		rooms[cid] = c
		save()
	} else {
		c.LastSeen = time.Now().Unix()
		if cip != "" && cip != "127.0.0.1" { c.DeviceIP = cip }
	}
	res := *c
	mu.Unlock()
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(res)
}

func webAdmin(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost {
		_ = r.ParseMultipartForm(500 << 20)
		act := r.FormValue("action")
		mu.Lock()
		if act == "add" {
			cid, _ := strconv.Atoi(r.FormValue("cid"))
			if cid > 0 {
				rooms[cid] = &Room{ID: cid, Name: r.FormValue("cname"), DeviceIP: r.FormValue("cip"), Mode: "idle", UpdatedAt: time.Now().Unix()}
				save()
			}
		} else if act == "del" {
			cid, _ := strconv.Atoi(r.FormValue("cid"))
			delete(rooms, cid)
			save()
		} else if act == "send" {
			tgt, mode, content := r.FormValue("target"), r.FormValue("mode"), ""
			now := time.Now().Unix()
			if mode == "live" { content = r.FormValue("live_url") }
			if mode == "text" { content = r.FormValue("msg_text") }
			if mode == "media" {
				if f, h, err := r.FormFile("media_file"); err == nil {
					defer f.Close()
					fn := fmt.Sprintf("uploads/%d%s", now, filepath.Ext(h.Filename))
					if dst, err := os.Create(fn); err == nil { _, _ = io.Copy(dst, f); dst.Close(); content = fn }
				}
			}
			if tgt == "all" {
				for _, c := range rooms { c.Mode = mode; c.Content = content; c.UpdatedAt = now }
			} else if cid, _ := strconv.Atoi(tgt); rooms[cid] != nil {
				rooms[cid].Mode = mode; rooms[cid].Content = content; rooms[cid].UpdatedAt = now
			}
			save()
		}
		mu.Unlock()
	}
	mu.RLock()
	var list []*Room
	for _, c := range rooms { list = append(list, c) }
	mu.RUnlock()
	sort.Slice(list, func(i, j int) bool { return list[i].ID < list[j].ID })
	next := 1
	if len(list) > 0 { next = list[len(list)-1].ID + 1 }
	t := template.Must(template.New("u").Funcs(template.FuncMap{"isOn": func(l int64) bool { return time.Now().Unix()-l < 15 }}).Parse(uiHTML))
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = t.Execute(w, map[string]interface{}{"IP": localIP, "List": list, "Next": next})
}
