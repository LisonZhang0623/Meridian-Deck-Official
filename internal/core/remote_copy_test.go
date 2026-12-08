package core

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
)

func testPOSIXPath(name string) string {
	value := filepath.ToSlash(name)
	if runtime.GOOS == "windows" {
		return "/" + value
	}
	return value
}

func remoteCopyPython(t *testing.T) string {
	t.Helper()
	for _, name := range []string{"python3", "python"} {
		if executable, err := exec.LookPath(name); err == nil {
			if exec.Command(executable, "-I", "-c", "import ssl; assert ssl.HAS_TLSv1_2").Run() == nil {
				return executable
			}
		}
	}
	t.Skip("Python 3 with TLS unavailable")
	return ""
}

func TestRemoteCopyLoopback(t *testing.T) {
	for _, scenario := range []string{"direct", "unreachable", "no-python"} {
		t.Run(scenario, func(t *testing.T) {
			route := "relay"
			if scenario == "direct" {
				route = "direct"
			}
			var python string
			if scenario != "no-python" {
				python = remoteCopyPython(t)
			}
			var blockedPort int
			if scenario == "unreachable" {
				listener, err := net.Listen("tcp", "127.0.0.1:0")
				if err != nil {
					t.Fatal(err)
				}
				defer listener.Close()
				blockedPort = listener.Addr().(*net.TCPAddr).Port
				go func() {
					for {
						socket, err := listener.Accept()
						if err != nil {
							return
						}
						_ = socket.Close()
					}
				}()
			}
			setup := func(f *sshToolsFixture, _ *ssh.ServerConfig) {
				f.diskSFTP = true
				f.execCommand = func(channel ssh.Channel, command string) bool {
					if command != "exec python3 -I -u -c "+ShellQuote(remoteCopyScript) {
						return false
					}
					if python == "" {
						sshTestExit(channel, 127)
						return true
					}
					input := bufio.NewReader(channel)
					line, err := input.ReadBytes('\n')
					var config map[string]any
					if err != nil || json.Unmarshal(line, &config) != nil {
						sshTestExit(channel, 1)
						return true
					}
					if host := config["host"]; host != nil && host != "127.0.0.1" {
						sshTestExit(channel, 1)
						return true
					}
					if blockedPort > 0 && config["mode"] == "send" {
						config["port"] = blockedPort
					}
					script := remoteCopyScript
					if runtime.GOOS == "windows" {
						// The production worker uses POSIX no-follow opens. The loopback
						// fixture maps its trusted temporary paths into native Windows paths.
						config["path"] = strings.TrimPrefix(config["path"].(string), "/")
						script = "import os\nos.O_NOFOLLOW = 0\nos.O_NONBLOCK = 0\n" + script
					}
					cmd := exec.Command(python, "-I", "-u", "-c", script)
					in, err := cmd.StdinPipe()
					if err != nil {
						sshTestExit(channel, 1)
						return true
					}
					var diagnostic bytes.Buffer
					cmd.Stdout, cmd.Stderr = channel, io.MultiWriter(channel.Stderr(), &diagnostic)
					if cmd.Start() != nil {
						sshTestExit(channel, 1)
						return true
					}
					_ = json.NewEncoder(in).Encode(config)
					go func() {
						_, _ = io.Copy(io.Discard, input)
						_ = in.Close()
					}()
					err = cmd.Wait()
					if diagnostic.Len() > 0 {
						t.Logf("Python %s: %s", config["mode"], diagnostic.String())
					}
					status := uint32(0)
					if err != nil {
						status = 1
					}
					sshTestExit(channel, status)
					return true
				}
			}
			from, to := newSSHToolsFixture(t, setup), newSSHToolsFixture(t, setup)
			manager, events, _ := sshTestConnect(t, from)
			password := "test-password"
			if err := manager.Connect("target", to.profile(), Credentials{Password: &password}, nil); err != nil {
				t.Fatal(err)
			}
			sshTestEventually(t, func() bool { return events.state("target", "verifying") })
			if err := manager.Trust("target", true); err != nil {
				t.Fatal(err)
			}
			sshTestEventually(t, func() bool { return events.state("target", "connected") })
			dir := t.TempDir()
			name := "report.bin"
			source := filepath.Join(t.TempDir(), name)
			content := bytes.Repeat([]byte("cross-server\n"), 40_000)
			if err := os.WriteFile(source, content, 0600); err != nil {
				t.Fatal(err)
			}
			queue := NewTransfers(manager, nil, nil)
			defer queue.Close()
			if err := queue.CopyRemote("first", "target", []string{testPOSIXPath(source)}, testPOSIXPath(dir)); err != nil {
				t.Fatal(err)
			}
			if err := queue.Wait(queue.order[0]); err != nil {
				t.Fatal(err)
			}
			if chosen := queue.jobs[queue.order[0]].transfer.Route; chosen != route {
				t.Fatalf("wanted route %s, got %s", route, chosen)
			}
			if throughSFTP := from.sftpBytes.Load() + to.sftpBytes.Load(); (throughSFTP < int64(len(content))) != (route == "direct") {
				t.Fatalf("unexpected SFTP traffic %d for %s", throughSFTP, route)
			}
			target := filepath.Join(dir, name)
			result, err := os.ReadFile(target)
			if err != nil || !bytes.Equal(result, content) {
				t.Fatalf("file differs: %v", err)
			}
			if err := os.WriteFile(source, []byte("new content"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := queue.CopyRemote("first", "target", []string{testPOSIXPath(source)}, testPOSIXPath(dir)); err != nil {
				t.Fatal(err)
			}
			if err := queue.Wait(queue.order[1]); err == nil {
				t.Fatal("accepted existing target")
			}
			result, err = os.ReadFile(target)
			if err != nil || !bytes.Equal(result, content) {
				t.Fatalf("overwrote existing target: %v", err)
			}
			if files, err := os.ReadDir(dir); err != nil || len(files) != 1 {
				t.Fatalf("staging files were left behind: %v %v", files, err)
			}

			folder := filepath.Join(t.TempDir(), "project")
			nested := filepath.Join(folder, "data")
			if err := os.MkdirAll(filepath.Join(nested, "empty"), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(nested, "report.bin"), content, 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(folder, "readme.txt"), []byte("folder copy"), 0600); err != nil {
				t.Fatal(err)
			}
			before := from.sftpBytes.Load() + to.sftpBytes.Load()
			if err := queue.CopyRemote("first", "target", []string{testPOSIXPath(folder)}, testPOSIXPath(dir)); err != nil {
				t.Fatal(err)
			}
			id := queue.order[2]
			if err := queue.Wait(id); err != nil {
				t.Fatal(err)
			}
			folderJob := queue.jobs[id].transfer
			if folderJob.Route != route || folderJob.Size != int64(len(content)+len("folder copy")) || folderJob.Transferred != folderJob.Size {
				t.Fatalf("incorrect folder transfer result: %+v", folderJob)
			}
			if throughSFTP := from.sftpBytes.Load() + to.sftpBytes.Load() - before; (throughSFTP < int64(len(content))) != (route == "direct") {
				t.Fatalf("unexpected directory transport traffic %d for %s", throughSFTP, route)
			}
			destination := filepath.Join(dir, "project")
			copied, err := os.ReadFile(filepath.Join(destination, "data", "report.bin"))
			if err != nil || !bytes.Equal(copied, content) {
				t.Fatalf("nested file differs: %v", err)
			}
			if rest, err := os.ReadDir(filepath.Join(destination, "data", "empty")); err != nil || len(rest) != 0 {
				t.Fatalf("empty directory was lost: %v %v", rest, err)
			}
			if err := queue.CopyRemote("first", "target", []string{testPOSIXPath(folder)}, testPOSIXPath(dir)); err != nil {
				t.Fatal(err)
			}
			if err := queue.Wait(queue.order[3]); err == nil {
				t.Fatal("overwrote a same-name directory")
			}
			if files, err := os.ReadDir(dir); err != nil || len(files) != 2 {
				t.Fatalf("unexpected destination contents: %v %v", files, err)
			}
		})
	}
}
