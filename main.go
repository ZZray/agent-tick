// Tick：本机的 agent 任务进度与通知。一个 exe：HTTP API + MCP + 内嵌网页，Windows 上再带托盘和置顶悬浮窗。
//
//	tick                 启动服务、托盘和悬浮窗
//	tick -headless       只启动服务（浏览器访问，或给别的机器做后台）
//	tick mcp             stdio MCP 桥，给只支持 stdio 的客户端用；服务没开会自动拉起
package main

import (
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

func defaultDataDir() string {
	if d := os.Getenv("TICK_DATA_DIR"); d != "" {
		return d
	}
	if d, err := os.UserConfigDir(); err == nil { // Windows 上是 %APPDATA%
		return filepath.Join(d, "Tick")
	}
	return ".tick"
}

func defaultPort() int {
	if p, err := strconv.Atoi(os.Getenv("TICK_PORT")); err == nil && p > 0 {
		return p
	}
	return 7357
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == "gateway" {
		attachConsole()
		os.Exit(runGateway(os.Args[2:]))
	}
	if len(os.Args) > 1 && os.Args[1] == "mcp" {
		os.Exit(runBridge(defaultPort()))
	}
	if len(os.Args) > 1 && (os.Args[1] == "install" || os.Args[1] == "uninstall") {
		attachConsole()
		os.Exit(runInstall(os.Args[1:]))
	}
	if len(os.Args) > 1 && (os.Args[1] == "update" || os.Args[1] == "version") {
		attachConsole()
		os.Exit(runUpdateCLI(os.Args[1]))
	}
	if len(os.Args) > 1 && cliCommands[os.Args[1]] {
		attachConsole() // GUI 程序从终端调用时把输出接回终端
		os.Exit(runCLI(defaultPort(), os.Args[1:]))
	}
	port := flag.Int("port", defaultPort(), "监听端口（只绑定 127.0.0.1）")
	dataDir := flag.String("data", defaultDataDir(), "数据目录")
	headless := flag.Bool("headless", false, "只启动服务，不显示托盘和悬浮窗")
	flag.Parse()
	autoMCP := os.Getenv("TICK_MCP_AUTOSTART") == "1"
	setLang(langPref(*dataDir)) // 守护进程弹的错误框也要跟着语言走，所以在这里就定

	logFile := setupLog(*dataDir)
	defer logFile.Close()

	// 桌面模式：先当守护进程，真正干活的是子进程，崩了能自动重启（见 supervisor.go）。
	// 已经有一个 Tick 在跑就只把它叫出来
	if !*headless && desktopSupported && !isWorker() && os.Getenv("TICK_NO_SUPERVISOR") != "1" {
		if os.Getenv("TICK_RESTART") != "1" && reuseExistingTick(*port, autoMCP) {
			return
		}
		supervise(*dataDir, os.Args[1:])
		return
	}

	cleanupOld()
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", *port))
	// 更新后重启：旧进程还在退出，端口要等一会儿才空出来
	for i := 0; err != nil && os.Getenv("TICK_RESTART") == "1" && i < 50; i++ {
		time.Sleep(200 * time.Millisecond)
		ln, err = net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", *port))
	}
	if err != nil {
		// 已经有一个 Tick 在跑：把它的悬浮窗叫出来就退出
		if reuseExistingTick(*port, autoMCP) {
			return
		}
		fatal(fmt.Sprintf(L("端口 %d 被别的程序占用了。用 -port 换一个端口，或设置 TICK_PORT。", "Port %d is used by another program. Pick another one with -port or set TICK_PORT."), *port))
	}
	store, err := OpenStore(*dataDir)
	if err != nil {
		fatal(L("数据文件打不开：", "Could not open the data file: ") + err.Error())
	}
	srv := &Server{store: store, port: *port, desktop: !*headless && desktopSupported, mcp: newMCPSessions()}
	srv.ensureCallbacks()
	srv.mcp.auto = autoMCP
	serve := func() {
		httpSrv := &http.Server{Handler: srv.autoHandler(srv.Handler()), ReadHeaderTimeout: 10 * time.Second}
		go srv.watchMCP()
		go func() {
			if err := httpSrv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
				log.Printf("HTTP 服务退出：%v", err)
			}
		}()
		log.Printf("Tick %s 已启动：http://127.0.0.1:%d  数据：%s", version, *port, *dataDir)
		go func() { // 放太久没读的通知自动算已读：启动时清一遍，之后每 10 分钟一次
			for {
				store.ExpireOld()
				time.Sleep(10 * time.Minute)
			}
		}()
		go func() { // 统一自动归档扫描（桌面端与 headless 一致），每 30 秒检查一次
			for {
				time.Sleep(30 * time.Second)
				store.AutoArchive()
			}
		}()
	}

	if srv.desktop {
		runDesktop(srv, serve) // 桌面端挂好回调后才开始接请求；阻塞到用户从托盘退出
		if err := store.Flush(); err != nil {
			log.Printf("退出前写盘失败：%v", err)
		}
		logFile.Close()
		os.Exit(exitCode) // 0 = 正常退出；exitRestart = 已换好新版本，守护进程用新文件重启
	}
	done := make(chan struct{})
	srv.mcp.quit = func() { close(done) }
	serve()
	fmt.Printf("Tick %s 已启动：http://127.0.0.1:%d\nMCP：http://127.0.0.1:%d/mcp\n数据：%s\n", version, *port, *port, *dataDir)
	<-done
	if err := store.Flush(); err != nil {
		log.Printf("退出前写盘失败：%v", err)
	}
}

// 日志同时写到数据目录，GUI 模式没有控制台时也能查
func setupLog(dir string) *os.File {
	_ = os.MkdirAll(dir, 0o755)
	path := filepath.Join(dir, "tick.log")
	trimLog(path, logLimit)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return os.Stderr
	}
	log.SetOutput(&trimWriter{f: f})
	log.SetFlags(log.LstdFlags | log.Lmicroseconds) // 事件挨得近，时间要带小数秒才分得出先后
	return f
}

// 两个 stdio 桥同时启动时，后到的进程只复用服务，不能触发用户打开桌面的常驻语义。
func reuseExistingTick(port int, autoMCP bool) bool {
	if !pingTick(port) {
		return false
	}
	if !autoMCP {
		_ = showExisting(port)
	}
	return true
}

func pingTick(port int) bool {
	c := http.Client{Timeout: 1500 * time.Millisecond}
	r, err := c.Get(fmt.Sprintf("http://127.0.0.1:%d/api/health", port))
	if err != nil {
		return false
	}
	r.Body.Close()
	return r.StatusCode == 200
}
