package main

import (
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"local/qplay/internal/quark"
)

func main() {
	if err := runApp(); err != nil {
		report(err.Error())
	}
}
func runApp() error {
	// Claim the download records before loading them and keep ownership until
	// after app.close has finished writing all pending progress.
	instance, err := startInstance()
	if err != nil || instance == nil {
		return err
	}
	defer instance.close()
	cache, err := os.UserCacheDir()
	if err != nil {
		return errors.New("无法访问用户目录")
	}
	dir := filepath.Join(cache, "QPlay")
	if err = os.MkdirAll(dir, 0700); err != nil {
		return errors.New("无法创建用户数据目录")
	}
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return errors.New("本机播放服务启动失败，请检查本机网络设置")
	}
	defer ln.Close()
	exe, err := os.Executable()
	if err != nil {
		return errors.New("无法定位应用目录")
	}
	a := newApp(ln.Addr().String(), engine(filepath.Dir(exe)), dir, quark.NewPersistent(dir))
	srv := http.Server{Handler: a, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 20 * time.Second, IdleTimeout: 90 * time.Second, MaxHeaderBytes: 32 << 10}
	go func() { _ = srv.Serve(ln) }()
	defer a.close()
	defer srv.Close()
	return instance.display("http://"+a.host+"/#"+a.secret, dir, a.downloading)
}
