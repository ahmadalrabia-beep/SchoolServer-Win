package main

import (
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

type Classroom struct {
	ID        int    `json:"id"`
	Name      string `json:"name"`
	DeviceIP  string `json:"device_ip"`
	Mode      string `json:"mode"`
	Content   string `json:"content"`
	LastSeen  int64  `json:"last_seen"`
	UpdatedAt int64  `json:"updated_at"`
}

type ServerData struct {
	Password   string             `json:"password"`
	Classrooms map[int]*Classroom `json:"classrooms"`
}

var (
	dataFile = "school_data.json"
	state    = ServerData{
		Password:   "123456",
		Classrooms: make(map[int]*Classroom),
	}
	mu       sync.RWMutex
	localIP  = "127.0.0.1"
	sessions = make(map[string]bool)
)

func getLocalIP() string {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return "127.0.0.1"
	}
	for _, address := range addrs {
		if ipnet, ok := address.(*net.IPNet); ok && !ipnet.IP.IsLoopback() {
			if ipnet.IP.To4() != nil {
				ip := ipnet.IP.String()
				if !strings.HasPrefix(ip, "172.") && !strings.HasPrefix(ip, "169.254.") {
					return ip
				}
			}
		}
	}
	return "127.0.0.1"
}

func loadData() {
	mu.Lock()
	defer mu.Unlock()
	b, err := os.ReadFile(dataFile)
	if err == nil {
		_ = json.Unmarshal(b, &state)
	}
	if state.Classrooms == nil {
		state.Classrooms = make(map[int]*Classroom)
	}
}

func saveData() {
	b, _ := json.MarshalIndent(state, "", "  ")
	_ = os.WriteFile(dataFile, b, 0644)
}

func startMediaMTXIfExists() {
	if _, err := os.Stat("mediamtx.exe"); err == nil {
		cmd := exec.Command(".\\mediamtx.exe")
		_ = cmd.Start()
		fmt.Println("[+] تم تشغيل سيرفر البث المباشر MediaMTX تلقائياً.")
	}
}

func openBrowser(url string) {
	_ = exec.Command("rundll32", "url.dll,FileProtocolHandler", url).Start()
}

func main() {
	os.MkdirAll("uploads", 0755)
	loadData()
	localIP = getLocalIP()
	startMediaMTXIfExists()

	http.Handle("/uploads/", http.StripPrefix("/uploads/", http.FileServer(http.Dir("uploads"))))
	http.Handle("/school/uploads/", http.StripPrefix("/school/uploads/", http.FileServer(http.Dir("uploads"))))

	// واجهة استعلام شاشة الفصل (متوافقة 100% مع تطبيق SchoolTV.apk)
	http.HandleFunc("/display.php", handleDisplay)
	http.HandleFunc("/school/display.php", handleDisplay)

	// لوحة التحكم الرئيسية
	http.HandleFunc("/", handleAdmin)
	http.HandleFunc("/admin.php", handleAdmin)
	http.HandleFunc("/school/admin.php", handleAdmin)

	fmt.Println("==================================================")
	fmt.Println("   نظام البث والعرض المدرسي الذكي (SchoolServer)   ")
	fmt.Println("==================================================")
	fmt.Printf("رابط لوحة التحكم : http://%s/admin.php\n", localIP)
	fmt.Printf("رابط السيرفر للتلفاز : http://%s\n", localIP)
	fmt.Printf("رابط البث المباشر : http://%s:8889/live/school\n", localIP)
	fmt.Println("كلمة المرور الافتراضية : " + state.Password)
	fmt.Println("--------------------------------------------------")
	fmt.Println("لا تغلق هذه النافذة أثناء عمل السيرفر...")

	go func() {
		time.Sleep(1 * time.Second)
		openBrowser("http://localhost/admin.php")
	}()

	err := http.ListenAndServe(":80", nil)
	if err != nil {
		fmt.Println("تنبيه: المنفذ 80 مستخدم من برنامج آخر، جاري التشغيل على المنفذ 8080...")
		openBrowser("http://localhost:8080/admin.php")
		_ = http.ListenAndServe(":8080", nil)
	}
}

func handleDisplay(w http.ResponseWriter, r *http.Request) {
	cid, _ := strconv.Atoi(r.URL.Query().Get("class"))
	if cid <= 0 {
		cid = 1
	}
	clientIP := strings.Split(r.RemoteAddr, ":")[0]

	mu.Lock()
	c, exists := state.Classrooms[cid]
	if !exists {
		// تسجيل تلقائي للشاشة الجديدة فور اتصالها لأول مرة
		c = &Classroom{
			ID:        cid,
			Name:      fmt.Sprintf("شاشة جديدة (%d)", cid),
			DeviceIP:  clientIP,
			Mode:      "idle",
			Content:   "",
			LastSeen:  time.Now().Unix(),
			UpdatedAt: time.Now().Unix(),
		}
		state.Classrooms[cid] = c
		saveData()
	} else {
		c.LastSeen = time.Now().Unix()
		if clientIP != "" && clientIP != "127.0.0.1" {
			c.DeviceIP = clientIP
		}
	}
	resp := *c
	mu.Unlock()

	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(resp)
}

func handleAdmin(w http.ResponseWriter, r *http.Request) {
	cookie, err := r.Cookie("school_session")
	isAuth := err == nil && sessions[cookie.Value]

	if r.URL.Query().Get("logout") == "1" {
		if cookie != nil {
			delete(sessions, cookie.Value)
		}
		http.Redirect(w, r, "/admin.php", http.StatusSeeOther)
		return
	}

	var msg string
	if r.Method == http.MethodPost {
		_ = r.ParseMultipartForm(500 << 20)
		action := r.FormValue("action")

		if action == "login" {
			if r.FormValue("password") == state.Password {
				tok := strconv.FormatInt(time.Now().UnixNano(), 36)
				sessions[tok] = true
				http.SetCookie(w, &http.Cookie{Name: "school_session", Value: tok, Path: "/"})
				http.Redirect(w, r, "/admin.php", http.StatusSeeOther)
				return
			}
			msg = "كلمة المرور غير صحيحة!"
		} else if isAuth {
			mu.Lock()
			switch action {
			case "add_device":
				cid, _ := strconv.Atoi(r.FormValue("cid"))
				cname := strings.TrimSpace(r.FormValue("cname"))
				cip := strings.TrimSpace(r.FormValue("cip"))
				if cid > 0 && cname != "" {
					state.Classrooms[cid] = &Classroom{
						ID:        cid,
						Name:      cname,
						DeviceIP:  cip,
						Mode:      "idle",
						UpdatedAt: time.Now().Unix(),
					}
					saveData()
					msg = "تمت إضافة الشاشة بنجاح!"
				}
			case "delete_device":
				cid, _ := strconv.Atoi(r.FormValue("cid"))
				delete(state.Classrooms, cid)
				saveData()
				msg = "تم حذف الشاشة من القائمة."
			case "rename_device":
				cid, _ := strconv.Atoi(r.FormValue("cid"))
				if c, ok := state.Classrooms[cid]; ok {
					c.Name = strings.TrimSpace(r.FormValue("cname"))
					c.DeviceIP = strings.TrimSpace(r.FormValue("cip"))
					saveData()
					msg = "تم تحديث بيانات الشاشة."
				}
			case "send_cmd":
				target := r.FormValue("target")
				mode := r.FormValue("mode")
				content := ""
				now := time.Now().Unix()

				if mode == "live" {
					content = strings.TrimSpace(r.FormValue("live_url"))
				} else if mode == "text" {
					content = strings.TrimSpace(r.FormValue("msg_text"))
				} else if mode == "media" {
					file, header, err := r.FormFile("media_file")
					if err == nil {
						defer file.Close()
						ext := filepath.Ext(header.Filename)
						fname := fmt.Sprintf("uploads/%d%s", time.Now().UnixNano(), ext)
						dst, err := os.Create(fname)
						if err == nil {
							_, _ = io.Copy(dst, file)
							dst.Close()
							content = fname
						}
					}
				}

				if target == "all" {
					for _, c := range state.Classrooms {
						c.Mode = mode
						c.Content = content
						c.UpdatedAt = now
					}
				} else {
					cid, _ := strconv.Atoi(target)
					if c, ok := state.Classrooms[cid]; ok {
						c.Mode = mode
						c.Content = content
						c.UpdatedAt = now
					}
				}
				saveData()
				msg = "تم إرسال الأمر وتحديث الشاشات بنجاح!"
			}
			mu.Unlock()
		}
	}

	if !isAuth {
		renderLogin(w, msg)
		return
	}
	renderDashboard(w, msg)
}

func renderLogin(w http.ResponseWriter, errMsg string) {
	html := `<!DOCTYPE html><html lang="ar" dir="rtl"><head><meta charset="UTF-8"><title>دخول النظام</title>
<style>body{font-family:Tahoma,Arial;background:#0f172a;color:#fff;display:flex;justify-content:center;align-items:center;height:100vh;margin:0}
.box{background:#1e293b;padding:35px;border-radius:14px;width:330px;text-align:center;box-shadow:0 10px 30px rgba(0,0,0,.5)}
input,button{width:100%;padding:12px;margin-top:12px;border-radius:8px;border:none;font-size:16px;box-sizing:border-box}
button{background:#2563eb;color:#fff;font-weight:bold;cursor:pointer}</style></head>
<body><div class="box"><h2>نظام البث المدرسي الذكي</h2><p style="color:#94a3b8">سيرفر المدرسة المحلي المستقل</p>
` + func() string {
		if errMsg != "" {
			return `<p style="color:#f87171">` + errMsg + `</p>`
		}
		return ""
	}() + `
<form method="post"><input type="hidden" name="action" value="login">
<input type="password" name="password" placeholder="أدخل كلمة المرور" required>
<button type="submit">تسجيل الدخول</button></form></div></body></html>`
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write([]byte(html))
}

func renderDashboard(w http.ResponseWriter, msg string) {
	mu.RLock()
	var list []*Classroom
	for _, c := range state.Classrooms {
		list = append(list, c)
	}
	mu.RUnlock()
	sort.Slice(list, func(i, j int) bool { return list[i].ID < list[j].ID })

	tmpl := `<!DOCTYPE html><html lang="ar" dir="rtl"><head><meta charset="UTF-8"><title>لوحة التحكم المركزية</title>
<style>
body{font-family:Tahoma,Arial;background:#f1f5f9;margin:0;padding:20px;color:#0f172a}
.header{background:#0f172a;color:#fff;padding:18px 25px;border-radius:12px;display:flex;justify-content:space-between;align-items:center}
.panel{background:#fff;padding:20px;border-radius:12px;margin-top:20px;box-shadow:0 2px 10px rgba(0,0,0,.06)}
.row{display:flex;gap:15px;flex-wrap:wrap;margin-bottom:15px}
.col{flex:1;min-width:200px}
label{display:block;font-weight:bold;margin-bottom:6px;color:#334155}
select,input,textarea{width:100%;padding:10px;border:1px solid #cbd5e1;border-radius:8px;font-size:15px;box-sizing:border-box}
.btn{background:#2563eb;color:#fff;border:none;padding:11px 22px;border-radius:8px;font-size:15px;font-weight:bold;cursor:pointer}
.btn-green{background:#16a34a}
.btn-red{background:#dc2626;padding:5px 10px;font-size:12px}
.grid{display:grid;grid-template-columns:repeat(auto-fill,minmax(260px,1fr));gap:15px;margin-top:15px}
.card{background:#fff;padding:16px;border-radius:12px;border-right:5px solid #94a3b8;box-shadow:0 2px 8px rgba(0,0,0,.06)}
.online{border-right-color:#16a34a}
.badge{padding:3px 9px;border-radius:12px;font-size:12px;color:#fff;background:#64748b}
.badge-on{background:#16a34a}
