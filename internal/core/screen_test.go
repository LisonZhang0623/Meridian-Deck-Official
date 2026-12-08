package core

import (
	"io"
	"sync/atomic"
	"testing"

	"golang.org/x/crypto/ssh"
)

func TestScreenLoopback(t *testing.T) {
	var created, stopped, resumed atomic.Bool
	f := newSSHToolsFixture(t, func(f *sshToolsFixture, _ *ssh.ServerConfig) {
		f.execCommand = func(channel ssh.Channel, command string) bool {
			switch command {
			case "LC_ALL=C screen -ls":
				if !created.Load() || stopped.Load() {
					_, _ = io.WriteString(channel, "No Sockets found in /run/screen/S-test.\r\n")
					sshTestExit(channel, 1)
					return true
				}
				_, _ = io.WriteString(channel, "There is a screen on:\r\n\t4251.training\t(11/25/26 09:00:00)\t(Detached)\r\n\t4252.job\t(Attached)\r\n\t4253.old\t(Dead ???)\r\n")
			case "screen -dmS 'training'":
				created.Store(true)
			case "screen -S '4251.training' -X quit":
				stopped.Store(true)
			case "exec screen -r '4251.training'":
				resumed.Store(true)
				_, _ = io.WriteString(channel, "Restored screen\r\n")
				_, _ = io.Copy(io.Discard, channel)
			default:
				return false
			}
			sshTestExit(channel, 0)
			return true
		}
	})
	manager, events, profile := sshTestConnect(t, f)
	if list, err := manager.ListScreen("first"); err != nil || len(list) != 0 {
		t.Fatalf("empty list: %v %v", list, err)
	}
	if err := manager.CreateScreen("first", "-bad"); err == nil {
		t.Fatal("accepted an invalid name")
	}
	if err := manager.CreateScreen("first", "training"); err != nil {
		t.Fatal(err)
	}
	list, err := manager.ListScreen("first")
	if err != nil || len(list) != 3 || list[0].ID != "4251.training" || list[0].Status != "detached" || list[1].Status != "attached" || list[2].Status != "dead" {
		t.Fatalf("unexpected session list: %v %v", list, err)
	}
	if err := manager.NewScreenTerminal("restored", "first", profile, list[0].ID); err != nil {
		t.Fatal(err)
	}
	sshTestEventually(t, func() bool { return resumed.Load() && events.state("restored", "connected") })
	if err := manager.TerminateScreen("first", list[0].ID); err != nil || !stopped.Load() {
		t.Fatalf("terminating Screen failed: %v", err)
	}
	if !events.state("first", "connected") || f.authentications.Load() != 1 {
		t.Fatal("Screen did not reuse the existing authenticated transport")
	}
}
