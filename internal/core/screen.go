package core

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"time"
)

type terminalMode struct {
	tmux, screen string
}

type ScreenSession struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Status string `json:"status"`
}

var screenIDPattern = regexp.MustCompile(`^[1-9][0-9]{0,15}\.[^\x00-\x1f\x7f/]{1,240}$`)
var screenListLine = regexp.MustCompile(`^\s*([0-9]+\.[^\t]+)[\t ]+\(([A-Za-z][A-Za-z ?-]*)\)\s*$`)

func (m *SSHManager) ConnectScreen(id string, profile Profile, credentials Credentials, jumps []Jump, screenID string) error {
	if !screenIDPattern.MatchString(screenID) {
		return errors.New("无效的 Screen 会话标识")
	}
	return m.connectChain(id, profile, credentials, jumps, terminalMode{screen: screenID})
}

func (m *SSHManager) NewScreenTerminal(id, sourceID string, profile Profile, screenID string) error {
	if !screenIDPattern.MatchString(screenID) {
		return errors.New("无效的 Screen 会话标识")
	}
	return m.newTerminal(id, sourceID, profile, nil, terminalMode{screen: screenID})
}

func (m *SSHManager) screenExec(id, command string) (string, string, error) {
	client, err := m.Client(id)
	if err != nil {
		return "", "", err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	return execBounded(ctx, client, command, 128*1024)
}

func (m *SSHManager) ListScreen(id string) ([]ScreenSession, error) {
	output, diagnostic, err := m.screenExec(id, "LC_ALL=C screen -ls")
	sessions := parseScreenList(output)
	if len(sessions) > 0 || strings.Contains(output, "No Sockets found in ") {
		return sessions, nil
	}
	if err != nil {
		return nil, errors.New("无法读取远端 Screen 会话，请检查 GNU Screen 是否已安装" + diagnosticSuffix(diagnostic))
	}
	return sessions, nil
}

func parseScreenList(output string) []ScreenSession {
	sessions := make([]ScreenSession, 0)
	for line := range strings.SplitSeq(output, "\n") {
		// Versions optionally include a timestamp between the identifier and status.
		fields := strings.Split(strings.TrimSpace(line), "\t")
		if len(fields) > 2 {
			line = fields[0] + "\t" + fields[len(fields)-1]
		}
		match := screenListLine.FindStringSubmatch(line)
		if len(match) == 0 {
			continue
		}
		id := strings.TrimSpace(match[1])
		if screenIDPattern.MatchString(id) {
			status := strings.ToLower(match[2])
			if strings.HasPrefix(status, "dead") {
				status = "dead"
			}
			sessions = append(sessions, ScreenSession{id, strings.SplitN(id, ".", 2)[1], status})
		}
	}
	return sessions
}

func (m *SSHManager) CreateScreen(id, name string) error {
	if !validTmuxName(name) {
		return errors.New("Screen 名称须为 1–64 个字母、数字、短横线或下划线，开头不能是短横线")
	}
	output, diagnostic, err := m.screenExec(id, "screen -dmS "+ShellQuote(name))
	if err != nil {
		return errors.New("无法创建远端 Screen 会话" + diagnosticSuffix(diagnostic+"\n"+output))
	}
	return nil
}

func (m *SSHManager) TerminateScreen(id, screenID string) error {
	if !screenIDPattern.MatchString(screenID) {
		return errors.New("无效的 Screen 会话标识")
	}
	output, diagnostic, err := m.screenExec(id, "screen -S "+ShellQuote(screenID)+" -X quit")
	if err != nil {
		return errors.New("无法终止远端 Screen 会话" + diagnosticSuffix(diagnostic+"\n"+output))
	}
	return nil
}
