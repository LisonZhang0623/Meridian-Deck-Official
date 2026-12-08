package core

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"os"
	"path"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

//go:embed remote_copy.py
var remoteCopyScript string

var errDirectUnavailable = errors.New("无法建立服务器间直传")

type remoteCopySource struct {
	id, identity, path string
}

func (t *Transfers) CopyRemote(sourceID, targetID string, paths []string, directory string) error {
	if sourceID == targetID || ValidateID(sourceID) != nil || ValidateID(targetID) != nil {
		return errors.New("请选择两个已连接的服务器")
	}
	if len(paths) == 0 || len(paths) > 100 || !path.IsAbs(directory) || ValidateRemotePath(directory) != nil {
		return errors.New("请选择有效的目标目录和 1–100 个项目")
	}
	sourceIdentity, err := t.conns.Identity(sourceID)
	if err != nil {
		return err
	}
	if _, err = t.conns.SFTP(sourceID); err != nil {
		return err
	}
	targetIdentity, err := t.conns.Identity(targetID)
	if err != nil {
		return err
	}
	if _, err = t.conns.SFTP(targetID); err != nil {
		return err
	}
	names := make(map[string]bool, len(paths))
	for _, from := range paths {
		name := path.Base(from)
		if !path.IsAbs(from) || ValidateRemotePath(from) != nil || ValidateEntryName(name) != nil || names[name] {
			return errors.New("源路径无效或所选文件存在同名")
		}
		names[name] = true
	}
	jobs := make([]*transferJob, 0, len(paths))
	for _, from := range paths {
		name := path.Base(from)
		ctx, cancel := context.WithCancel(context.Background())
		jobs = append(jobs, &transferJob{
			transfer: Transfer{ID: NewID(), SessionID: targetID, Name: name, Direction: "upload", RemotePath: path.Join(directory, name), Purpose: "remote", Status: "queued"},
			identity: targetIdentity, peer: &remoteCopySource{id: sourceID, identity: sourceIdentity, path: path.Clean(from)},
			ctx: ctx, cancel: cancel, outcome: &transferOutcome{done: make(chan struct{})},
		})
	}
	return t.queue(jobs)
}

func (t *Transfers) assertRemoteSource(job *transferJob) error {
	identity, err := t.conns.Identity(job.peer.id)
	if err != nil || identity != job.peer.identity {
		return errors.New("源服务器连接已变化，请重新发起传输")
	}
	return nil
}

func (t *Transfers) setTransferRoute(job *transferJob, route string) {
	t.mu.Lock()
	job.transfer.Route = route
	t.mu.Unlock()
	t.publish(job)
}

type remoteCopyProgress struct {
	total, base int64
	route       string
}

func (t *Transfers) copyRemote(job *transferJob, target *sftp.Client) error {
	if err := t.assertRemoteSource(job); err != nil {
		return err
	}
	source, closeSource, err := t.openChannel(job.ctx, job.peer.id)
	if err != nil {
		return err
	}
	defer closeSource()
	if err := t.assertRemoteSource(job); err != nil {
		return err
	}
	current, _, err := readFileMark(source.Lstat, job.peer.path)
	if err != nil {
		return err
	}
	if current.kind != "file" && current.kind != "directory" {
		return errors.New("跨服务器传输需要普通文件或文件夹")
	}
	destination := job.transfer.RemotePath
	if err := requireFreeTarget(target, destination); err != nil {
		return err
	}
	cleanup, err := t.conns.SFTP(job.transfer.SessionID)
	if err != nil {
		return err
	}
	if err := t.assertJob(job); err != nil {
		return err
	}
	if current.kind == "directory" {
		return t.copyRemoteDirectory(job, source, target, cleanup, current)
	}

	progress := &remoteCopyProgress{total: current.size}
	t.update(job, progress.total, 0, 0, true)
	stage, err := t.stageRemoteFile(job, source, target, cleanup, job.peer.path, path.Dir(destination), current, progress)
	if err != nil {
		return err
	}
	if err = t.commitRemoteCopy(job, target, stage); err != nil {
		_ = cleanup.Remove(stage)
	}
	return err
}

func requireFreeTarget(target *sftp.Client, destination string) error {
	mark, _, err := readFileMark(target.Lstat, destination)
	if err != nil {
		return err
	}
	if mark.kind != "" {
		return errors.New("目标已存在，未覆盖同名文件或文件夹")
	}
	return nil
}

func (t *Transfers) commitRemoteCopy(job *transferJob, target *sftp.Client, stage string) error {
	if err := t.assertRemoteSource(job); err != nil {
		return err
	}
	if err := requireFreeTarget(target, job.transfer.RemotePath); err != nil {
		return err
	}
	if err := t.beginCommit(job); err != nil {
		return err
	}
	return target.Rename(stage, job.transfer.RemotePath)
}

func (t *Transfers) copyRemoteDirectory(job *transferJob, source, target, cleanup *sftp.Client, original fileMark) (result error) {
	entries, err := scanTree(job.ctx, remoteTree(job.ctx, source, job.peer.path), true)
	if err != nil {
		return err
	}
	progress := &remoteCopyProgress{}
	for rel, mark := range entries {
		if unsupportedTreeEntry(mark) {
			return fmt.Errorf("文件夹包含符号链接或特殊文件 %q", rel)
		}
		if ValidateRemotePath(path.Join(job.peer.path, rel)) != nil || ValidateRemotePath(path.Join(job.transfer.RemotePath, rel)) != nil {
			return errors.New("目录内的文件路径过长或无效")
		}
		if mark.kind == "file" {
			if mark.size > maxSafeNumber-progress.total {
				return errors.New("目录总大小超出可处理范围")
			}
			progress.total += mark.size
		}
	}
	if err := t.assertJob(job); err != nil {
		return err
	}
	if err := t.assertRemoteSource(job); err != nil {
		return err
	}
	stage := path.Join(path.Dir(job.transfer.RemotePath), ".sshtool-"+NewID()+".part")
	if err := target.Mkdir(stage); err != nil {
		return err
	}
	var created []string
	defer func() {
		if result == nil {
			return
		}
		tree := remoteTree(job.ctx, cleanup, stage)
		for i := len(created) - 1; i >= 0; i-- {
			rel := created[i]
			if checkParents(tree.lstat, path.Dir(rel)) != nil {
				continue
			}
			if entries[rel].kind == "directory" {
				_ = cleanup.RemoveDirectory(path.Join(stage, rel))
			} else {
				_ = cleanup.Remove(path.Join(stage, rel))
			}
		}
		_ = cleanup.RemoveDirectory(stage)
	}()
	if err := target.Chmod(stage, 0700); err != nil {
		return err
	}
	t.update(job, progress.total, 0, 0, true)
	for _, rel := range treePaths(entries, nil) {
		if err := job.ctx.Err(); err != nil {
			return err
		}
		mark := entries[rel]
		dest := path.Join(stage, rel)
		if mark.kind == "directory" {
			if err := target.Mkdir(dest); err != nil {
				return err
			}
		} else {
			from := path.Join(job.peer.path, rel)
			if err := checkParents(remoteTree(job.ctx, source, job.peer.path).lstat, path.Dir(rel)); err != nil {
				return err
			}
			file, err := t.stageRemoteFile(job, source, target, cleanup, from, path.Dir(dest), mark, progress)
			if err != nil {
				return fmt.Errorf("复制 %q 失败: %w", rel, err)
			}
			if err := requireFreeTarget(target, dest); err != nil {
				_ = cleanup.Remove(file)
				return err
			}
			if err := target.Rename(file, dest); err != nil {
				_ = cleanup.Remove(file)
				return err
			}
			progress.base += mark.size
			t.update(job, progress.total, progress.base, 0, true)
		}
		created = append(created, rel)
	}
	latest, _, err := readFileMark(source.Lstat, job.peer.path)
	if err != nil || latest != original {
		return errors.New("传输期间源文件夹发生变化")
	}
	current, err := scanTree(job.ctx, remoteTree(job.ctx, source, job.peer.path), true)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(current, entries) {
		return errors.New("传输期间源文件夹内容发生变化")
	}
	return t.commitRemoteCopy(job, target, stage)
}

// Stages files next to the final destination. The caller owns the returned
// staging file and publishes it only after verifying the source and target.
func (t *Transfers) stageRemoteFile(job *transferJob, source, target, cleanup *sftp.Client, from, parent string, current fileMark, progress *remoteCopyProgress) (string, error) {
	checkSource := func() error {
		latest, _, err := readFileMark(source.Lstat, from)
		if err != nil || latest != current {
			return errors.New("传输期间源文件发生变化")
		}
		return nil
	}
	if err := checkSource(); err != nil {
		return "", err
	}
	var stages []string
	var retained string
	reserve := func() (string, error) {
		stage := path.Join(parent, ".sshtool-"+NewID()+".part")
		file, err := target.OpenFile(stage, os.O_WRONLY|os.O_CREATE|os.O_EXCL)
		if err != nil {
			return "", err
		}
		stages = append(stages, stage)
		return stage, errors.Join(file.Chmod(0600), file.Close())
	}
	defer func() {
		for _, stage := range stages {
			if stage != retained {
				_ = cleanup.Remove(stage)
			}
		}
	}()
	stage, err := reserve()
	if err != nil {
		return "", err
	}
	report := func(n int64, speed float64, publish bool) {
		t.update(job, progress.total, progress.base+n, speed, publish)
	}
	setRoute := func(route string) {
		if route == "relay" && progress.route == "direct" && progress.base > 0 {
			route = "mixed"
		}
		if route != progress.route {
			progress.route = route
			t.setTransferRoute(job, route)
		}
	}
	if progress.route == "relay" || progress.route == "mixed" {
		err = t.relayRemote(job, source, target, from, stage, current.size, report)
	} else {
		err = t.copyDirect(job, from, stage, current, func() { setRoute("direct") }, report)
		if errors.Is(err, errDirectUnavailable) && job.ctx.Err() == nil {
			setRoute("relay")
			if err = t.assertRemoteSource(job); err != nil {
				return "", err
			}
			stage, err = reserve()
			if err != nil {
				return "", err
			}
			err = t.relayRemote(job, source, target, from, stage, current.size, report)
		}
	}
	if err != nil {
		return "", err
	}
	if err := checkSource(); err != nil {
		return "", err
	}
	staged, _, err := readFileMark(target.Lstat, stage)
	if err != nil || staged.kind != "file" || staged.size != current.size {
		return "", errors.New("目标临时文件大小校验失败")
	}
	retained = stage
	return stage, nil
}

func (t *Transfers) relayRemote(job *transferJob, source, target *sftp.Client, from, stage string, size int64, report func(int64, float64, bool)) error {
	r, err := source.Open(from)
	if err != nil {
		return err
	}
	defer r.Close()
	w, err := target.OpenFile(stage, os.O_WRONLY|os.O_TRUNC)
	if err != nil {
		return err
	}
	meter := t.meter(job, size)
	meter.report = report
	err = copyTransfer(job, w, r, meter)
	return errors.Join(err, w.Close())
}

func transferCertificate() (cert, privateKey string, err error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return "", "", err
	}
	now := time.Now()
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Meridian Deck Transfer"}, NotBefore: now.Add(-24 * time.Hour), NotAfter: now.Add(24 * time.Hour),
		BasicConstraintsValid: true, IsCA: true,
		KeyUsage:    x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		return "", "", err
	}
	encodedKey, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return "", "", err
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})),
		string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: encodedKey})), nil
}

type directCopyEvent struct {
	side, line string
}

// Control messages and disposable TLS material travel over authenticated SSH.
// The file bytes travel only between the two remote Python processes.
func startCopyProcess(ctx context.Context, client *ssh.Client, side string, config map[string]any, events chan<- directCopyEvent) {
	go func() {
		select {
		case monitorExecutions <- struct{}{}:
			defer func() { <-monitorExecutions }()
		case <-ctx.Done():
			return
		}
		emit := func(line string) {
			select {
			case events <- directCopyEvent{side, line}:
			case <-ctx.Done():
			}
		}
		defer emit("closed")
		channel, err := client.NewSession()
		if err != nil {
			return
		}
		defer channel.Close()
		stop := context.AfterFunc(ctx, func() { _ = channel.Close() })
		defer stop()
		if ctx.Err() != nil {
			return
		}
		in, err := channel.StdinPipe()
		if err != nil {
			return
		}
		out, err := channel.StdoutPipe()
		if err != nil {
			return
		}
		if err = channel.Start("exec python3 -I -u -c " + ShellQuote(remoteCopyScript)); err != nil {
			return
		}
		if err := json.NewEncoder(in).Encode(config); err != nil {
			return
		}
		lines := bufio.NewScanner(out)
		lines.Buffer(make([]byte, 256), 256)
		for lines.Scan() && ctx.Err() == nil {
			emit(lines.Text())
		}
	}()
}

func (t *Transfers) copyDirect(job *transferJob, from, stage string, sourceMark fileMark, started func(), report func(int64, float64, bool)) error {
	size := sourceMark.size
	manager, ok := t.conns.(interface{ remoteCopyHost(string) string })
	if !ok {
		return errDirectUnavailable
	}
	host := manager.remoteCopyHost(job.transfer.SessionID)
	if host == "" {
		return errDirectUnavailable
	}
	destination, err := t.conns.Client(job.transfer.SessionID)
	if err != nil {
		return err
	}
	source, err := t.conns.Client(job.peer.id)
	if err != nil {
		return err
	}
	if err := t.assertJob(job); err != nil {
		return err
	}
	if err := t.assertRemoteSource(job); err != nil {
		return err
	}
	cert, key, err := transferCertificate()
	if err != nil {
		return err
	}
	ctx, stop := context.WithCancel(job.ctx)
	defer stop()
	setup := time.NewTimer(16 * time.Second)
	defer setup.Stop()
	var secret [32]byte
	if _, err := rand.Read(secret[:]); err != nil {
		return err
	}
	token := hex.EncodeToString(secret[:])
	events := make(chan directCopyEvent, 8)
	startCopyProcess(ctx, destination, "receive", map[string]any{
		"mode": "receive", "path": stage, "size": size, "cert": cert, "key": key, "token": token,
	}, events)
	var connected, sent, received, senderLaunched bool
	var startedAt time.Time
	var receivedBytes int64
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-setup.C:
			return errDirectUnavailable
		case event := <-events:
			switch {
			case event.side == "receive" && strings.HasPrefix(event.line, "ready ") && !senderLaunched:
				port, err := strconv.Atoi(strings.TrimPrefix(event.line, "ready "))
				if err != nil || port < 1 || port > 65535 {
					return errDirectUnavailable
				}
				senderLaunched = true
				startCopyProcess(ctx, source, "send", map[string]any{
					"mode": "send", "host": host, "port": port, "path": from, "size": size,
					"modified": time.Unix(0, sourceMark.modified).Unix(), "cert": cert, "token": token,
				}, events)
			case event.line == "started":
				if !connected {
					connected = true
					setup.Stop()
					startedAt = time.Now()
					started()
				}
			case event.line == "changed":
				return errors.New("传输期间源文件发生变化")
			case event.side == "receive" && strings.HasPrefix(event.line, "bytes ") && connected:
				count, err := strconv.ParseInt(strings.TrimPrefix(event.line, "bytes "), 10, 64)
				if err != nil || count < receivedBytes || count > size {
					return errors.New("直传进度异常")
				}
				receivedBytes = count
				report(count, float64(count)/max(.1, time.Since(startedAt).Seconds()), true)
			case event.line == "done":
				if event.side == "receive" {
					received = true
				} else {
					sent = true
				}
				if received && sent {
					return nil
				}
			case event.line == "closed" || event.line == "interrupted":
				if event.side == "receive" && received || event.side == "send" && sent {
					continue
				}
				if !connected {
					return errDirectUnavailable
				}
				return fmt.Errorf("服务器间直传中断（%s）", map[string]string{"send": "源服务器", "receive": "目标服务器"}[event.side])
			}
		}
	}
}
