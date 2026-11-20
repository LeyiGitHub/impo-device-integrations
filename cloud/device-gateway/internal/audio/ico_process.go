package audio

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sync"
	"time"
)

const maxPersistentPCMBytes = 8 << 20

type persistentICODecoder struct {
	mu      sync.Mutex
	command []string
	timeout time.Duration
	process *exec.Cmd
	stdin   io.WriteCloser
	stdout  io.ReadCloser
}

type persistentDecodeResult struct {
	pcm []byte
	err error
}

func newPersistentICODecoder(command []string, timeout time.Duration) *persistentICODecoder {
	return &persistentICODecoder{command: append([]string(nil), command...), timeout: timeout}
}

func (d *persistentICODecoder) Decode(payload []byte) ([]byte, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(payload) == 0 {
		return nil, errors.New("ico audio frame is empty")
	}
	if err := d.startLocked(); err != nil {
		return nil, err
	}

	result := make(chan persistentDecodeResult, 1)
	stdin, stdout := d.stdin, d.stdout
	go func() {
		pcm, err := transactPersistentICO(stdin, stdout, payload)
		result <- persistentDecodeResult{pcm: pcm, err: err}
	}()

	timer := time.NewTimer(d.timeout)
	defer timer.Stop()
	select {
	case decoded := <-result:
		if decoded.err != nil {
			_ = d.stopLocked()
			return nil, fmt.Errorf("persistent ico_decode failed: %w", decoded.err)
		}
		return decoded.pcm, nil
	case <-timer.C:
		_ = d.stopLocked()
		return nil, fmt.Errorf("persistent ico_decode timeout after %s", d.timeout)
	}
}

func (d *persistentICODecoder) Close() error {
	if d == nil {
		return nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.stopLocked()
}

func (d *persistentICODecoder) startLocked() error {
	if d.process != nil {
		return nil
	}
	if len(d.command) == 0 {
		return ErrICODecoderUnavailable
	}
	command := exec.Command(d.command[0], d.command[1:]...)
	stdin, err := command.StdinPipe()
	if err != nil {
		return fmt.Errorf("create persistent ico_decode stdin: %w", err)
	}
	stdout, err := command.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return fmt.Errorf("create persistent ico_decode stdout: %w", err)
	}
	command.Stderr = io.Discard
	if err := command.Start(); err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		return fmt.Errorf("start persistent ico_decode: %w", err)
	}
	d.process = command
	d.stdin = stdin
	d.stdout = stdout
	return nil
}

func (d *persistentICODecoder) stopLocked() error {
	if d.process == nil {
		return nil
	}
	process, stdin, stdout := d.process, d.stdin, d.stdout
	d.process, d.stdin, d.stdout = nil, nil, nil
	if stdin != nil {
		_ = stdin.Close()
	}
	if stdout != nil {
		_ = stdout.Close()
	}
	if process.Process != nil {
		_ = process.Process.Kill()
	}
	err := process.Wait()
	if err != nil && !errors.Is(err, os.ErrProcessDone) {
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) {
			return err
		}
	}
	return nil
}

func transactPersistentICO(stdin io.Writer, stdout io.Reader, payload []byte) ([]byte, error) {
	if len(payload) > int(^uint32(0)) {
		return nil, errors.New("ico frame exceeds persistent protocol limit")
	}
	var header [4]byte
	binary.BigEndian.PutUint32(header[:], uint32(len(payload)))
	if _, err := stdin.Write(header[:]); err != nil {
		return nil, err
	}
	if _, err := stdin.Write(payload); err != nil {
		return nil, err
	}
	if _, err := io.ReadFull(stdout, header[:]); err != nil {
		return nil, err
	}
	length := binary.BigEndian.Uint32(header[:])
	if length == 0 || length > maxPersistentPCMBytes || length%2 != 0 {
		return nil, fmt.Errorf("persistent ico_decode returned invalid pcm16 length %d", length)
	}
	pcm := make([]byte, int(length))
	if _, err := io.ReadFull(stdout, pcm); err != nil {
		return nil, err
	}
	return pcm, nil
}
