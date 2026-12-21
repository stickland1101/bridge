package main

// 通过反向隧道 relay 建立 /v1/session WS，发 stdin 读 stdout，验证双工。
import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/proto"
)

func main() {
	if len(os.Args) < 4 {
		fmt.Fprintln(os.Stderr, "用法: wscheck <url> <token> <cwd>")
		os.Exit(2)
	}
	url := os.Args[1]
	token := os.Args[2]
	cwd := os.Args[3]
	b := client.Backend{Name: "agent", URL: url, Token: token, Session: true, Exec: true}
	c := client.New(b)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	conn, err := c.Session(ctx, cwd, []string{"/bin/cat"})
	if err != nil {
		fmt.Println("SESSION-ERR", err)
		os.Exit(1)
	}
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(8 * time.Second))
	// 读第一帧 Meta
	_, data, err := conn.ReadMessage()
	if err != nil {
		fmt.Println("META-ERR", err)
		os.Exit(1)
	}
	f, _ := proto.Parse(data)
	fmt.Printf("META type=%x %s\n", f.Type, f.Data)
	// 发 stdin
	_ = conn.WriteMessage(2 /*binary*/, proto.New(proto.TypeStdin, []byte("ECHO_VIA_WS_TUNNEL\n")))
	// 发 EOF
	_ = conn.WriteMessage(2, proto.CtrlFrame(proto.Ctrl{EOF: true}))
	// 读到 stdout / exit
	got := ""
	deadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		_, d, err := conn.ReadMessage()
		if err != nil {
			break
		}
		fr, err := proto.Parse(d)
		if err != nil {
			continue
		}
		switch fr.Type {
		case proto.TypeStdout, proto.TypeStderr:
			got += string(fr.Data)
		case proto.TypeExit:
			code, _ := proto.ParseExit(fr.Data)
			fmt.Printf("EXIT code=%d\n", code)
			goto done
		}
	}
done:
	fmt.Printf("GOT=%q\n", got)
	if len(got) > 0 {
		fmt.Println("WS_TUNNEL_OK")
	} else {
		fmt.Println("WS_TUNNEL_EMPTY")
	}
}
