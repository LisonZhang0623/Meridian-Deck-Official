package core

import (
	"fmt"
	"io"
	"sync/atomic"
	"testing"

	"golang.org/x/crypto/ssh"
)

func TestGPUUsesFreshSampleInsteadOfTransientLoad(t *testing.T) {
	for _, latest := range []int{0, 37} {
		t.Run(fmt.Sprint(latest), func(t *testing.T) {
			var reads atomic.Int32
			fixture := newSSHToolsFixture(t, func(f *sshToolsFixture, _ *ssh.ServerConfig) {
				f.execCommand = func(channel ssh.Channel, command string) bool {
					if command != GPUCommand {
						return false
					}
					utilization := latest
					if reads.Add(1) == 1 {
						utilization = 99
					}
					_, _ = io.WriteString(channel, fmt.Sprintf("0, GPU-test, NVIDIA, %d, 100, 4096, 40, 24, 250, 0, P8\n", utilization))
					sshTestExit(channel, 0)
					return true
				}
			})
			manager, _, _ := sshTestConnect(t, fixture)
			tools := NewTools(manager, nil)
			defer tools.Close()
			snapshot, err := tools.GPUStatus("first")
			if err != nil || len(snapshot.Devices) != 1 {
				t.Fatalf("GPU sample: %+v %v", snapshot, err)
			}
			utilization := snapshot.Devices[0].Utilization
			if reads.Load() != 2 || utilization == nil || *utilization != float64(latest) {
				t.Fatalf("unexpected fresh sample: %+v, queries %d", snapshot, reads.Load())
			}
		})
	}
}
