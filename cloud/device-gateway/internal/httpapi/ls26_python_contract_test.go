package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"device-gateway/internal/ls26control"
	"device-gateway/internal/robot"
)

// Real Go Routes + real project Python provider + fake physical WebSocket.
// All credentials, account/device IDs and SQLite state are synthetic/temporary.
func TestLS26PythonProviderAgainstGatewayRoutes(t *testing.T) {
	python, source := os.Getenv("IMPO_LS26_CONTRACT_PYTHON"), os.Getenv("IMPO_LS26_CONTRACT_SOURCE")
	if python == "" || source == "" {
		t.Skip("set IMPO_LS26_CONTRACT_PYTHON and IMPO_LS26_CONTRACT_SOURCE for cross-language simulated contract")
	}
	if !filepath.IsAbs(python) || !filepath.IsAbs(source) {
		t.Fatal("contract Python/source paths must be absolute")
	}
	srv, hs, store := newLS26ControlServer(t)
	device, _ := ls26Connect(t, srv, hs.URL)
	config := map[string]any{"base_url": hs.URL, "user_id": "user-test", "tenant_id": "tenant_dev", "product_id": "product_dev", "device_id": "device_dev", "robot_device_id": "robot_dev", "source_node_id": "impo-node-test", "owner_ref": "synthetic-local-owner", "writes_enabled": true, "provider_state_path": filepath.Join(t.TempDir(), "provider.sqlite3"), "request_timeout_seconds": 3, "recovery_timeout_seconds": 2}
	encoded, _ := json.Marshal(config)
	script := `
import json, os, time, urllib.request, urllib.error
from impo_devices.core import DeviceError
from impo_devices.lifelike_network import LifeLikeNetworkProvider, PREFIX
cfg = json.loads(os.environ['IMPO_TEST_CONTRACT_CONFIG'])
p = LifeLikeNetworkProvider(cfg, 'unchanged-synthetic-chip')
state, health = p.execute('device.health', {}, request_id='contract-health', deadline=time.time()+10)
assert state == 'completed' and health['volume'] == 80, (state, health)
state, write = p.execute('speaker.set_volume', {'volume':70}, request_id='contract-write', deadline=time.time()+10)
assert state == 'device_received' and write['stored_volume'] == 70 and write['requested_volume'] == 70, (state, write)
assert write['execution_completed'] is None and write['audible_effect'] == 'not_observed'
original_time = write['volume_read_recorded_at']
state, recovered = p.query_operation('contract-write', time.time()+10)
assert state == 'device_received' and recovered['stored_volume'] == 70 and recovered['volume_read_recorded_at'] == original_time
state, duplicate = p.execute('speaker.set_volume', {'volume':70}, request_id='contract-write', deadline=time.time()+10)
assert state == 'device_received' and duplicate['recovered_original_operation'] is True
try:
    p.execute('speaker.set_volume', {'volume':71}, request_id='contract-write', deadline=time.time()+10)
except DeviceError as error:
    assert error.code == 'request_conflict'
else:
    raise AssertionError('changed original invoke was accepted')
with p._db() as db:
    row = db.execute("SELECT body_json FROM network_operations WHERE invoke_id=? AND phase='set_volume'", ('contract-write',)).fetchone()
body = json.loads(row['body_json']); body['arguments']['value'] = '71'
req = urllib.request.Request(cfg['base_url']+PREFIX+'/operations', data=json.dumps(body).encode(), headers={'Authorization':'Bearer '+os.environ['IMPO_LIFELIKE_NETWORK_TOKEN'],'Content-Type':'application/json'}, method='POST')
try:
    urllib.request.urlopen(req, timeout=3)
except urllib.error.HTTPError as error:
    response = json.load(error)
    assert error.code == 409 and response['error'] == 'action_conflict' and response['prior_operation_may_have_executed'] is True
else:
    raise AssertionError('changed ActionID binding accepted by real Go handler')
state, recovered = p.query_operation('contract-write', time.time()+10)
assert state == 'device_received' and recovered['stored_volume'] == 70
print('simulated_go_python_contract_passed: health, one setter, independent getter, original lookup, duplicate, collision')
`
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, python, "-c", script)
	cmd.Dir = source
	cmd.Env = append(os.Environ(), "PYTHONPATH="+source, "IMPO_TEST_CONTRACT_CONFIG="+string(encoded), "IMPO_LIFELIKE_NETWORK_TOKEN="+ls26TestToken)
	type completion struct {
		output []byte
		err    error
	}
	done := make(chan completion, 1)
	go func() { out, err := cmd.CombinedOutput(); done <- completion{out, err} }()
	volume := 80
	for i, expectedTool := range []string{"ls.get_device_info", "ls.set_volume", "ls.get_device_info"} {
		device.conn.SetReadDeadline(time.Now().Add(10 * time.Second))
		frame := device.readJSON(t)["data"].(map[string]any)
		params := frame["params"].(map[string]any)
		if frame["method"] != "tools/call" || params["name"] != expectedTool {
			t.Fatalf("dispatch %d: %+v", i, frame)
		}
		if expectedTool == "ls.set_volume" {
			if params["arguments"].(map[string]any)["value"] != "70" {
				t.Fatal("wrong actual set value")
			}
			volume = 70
			device.writeText(t, fmt.Sprintf(`{"id":%q,"action":"mcp","method":"tools/call","result":{"tool":"ls.set_volume","content":[{"type":"text","text":"已设置音量为70%%"}],"isError":false}}`, frame["id"]))
		} else {
			device.writeText(t, fmt.Sprintf(`{"id":%q,"action":"mcp","method":"tools/call","result":{"tool":"ls.get_device_info","content":[{"type":"text","text":"{\"volume\":%d}"}],"isError":false}}`, frame["id"], volume))
		}
	}
	result := <-done
	if result.err != nil {
		t.Fatalf("cross-language contract failed: %v\n%s", result.err, result.output)
	}
	t.Log(string(result.output))
	store.mu.Lock()
	count := len(store.records)
	store.mu.Unlock()
	if count != 3 {
		t.Fatalf("expected health read + one set + independent read, got %d", count)
	}
	assertNoDeviceWebSocketFrame(t, device)
}

func TestLS26PythonSpeechProviderAgainstGatewayRoutes(t *testing.T) {
	for _, epoch := range []int64{0, 1} {
		t.Run(fmt.Sprint(epoch), func(t *testing.T) { testLS26PythonSpeechProviderAgainstGatewayRoutes(t, epoch) })
	}
}

func testLS26PythonSpeechProviderAgainstGatewayRoutes(t *testing.T, epoch int64) {
	testLS26PythonPreparedSpeechProviderAgainstGatewayRoutes(t, epoch, "")
}

func TestLS26PythonSpeechProviderObservedCaptureFence(t *testing.T) {
	for _, mode := range []string{"media-recovered-before-asr", "retired-idle", "ended-dialogue"} {
		t.Run(mode, func(t *testing.T) {
			epoch := int64(0)
			if mode == "retired-idle" || mode == "ended-dialogue" {
				epoch = 1
			}
			testLS26PythonPreparedSpeechProviderAgainstGatewayRoutes(t, epoch, mode)
		})
	}
}

func testLS26PythonPreparedSpeechProviderAgainstGatewayRoutes(t *testing.T, epoch int64, mode string) {
	python, source := os.Getenv("IMPO_LS26_CONTRACT_PYTHON"), os.Getenv("IMPO_LS26_CONTRACT_SOURCE")
	if python == "" || source == "" {
		t.Skip("set IMPO_LS26_CONTRACT_PYTHON and IMPO_LS26_CONTRACT_SOURCE for simulated voice HTTP contract")
	}
	if !filepath.IsAbs(python) || !filepath.IsAbs(source) {
		t.Fatal("absolute fixture paths required")
	}
	texts := make(chan string, 4)
	address := startPhase6SynthesisServer(t, &phase6SynthesisContractFake{texts: texts})
	_, hs, store, s, _, media := voiceFixtureEpoch(t, address, true, epoch)
	if mode == "media-recovered-before-asr" {
		ls26RecoverObservedCaptureBeforeASR(t, s)
	}
	if mode == "retired-idle" {
		s.retireCurrentAgentAudioEpoch()
	}
	if mode == "ended-dialogue" {
		s.endContinuousConversation("simulated_explicit_end", "")
	}
	canonicalAudio := s.coordinatorSnapshot().AudioEpoch
	logicalState, sessionGeneration := s.coordinatorSnapshot().SessionState, s.sessionGeneration.Load()
	cfg := map[string]any{"base_url": hs.URL, "user_id": "user-test", "tenant_id": "tenant_dev", "product_id": "product_dev", "device_id": "device_dev", "robot_device_id": "robot_dev", "source_node_id": "impo-node-test", "owner_ref": "synthetic-local-owner", "voice_enabled": true, "provider_state_path": filepath.Join(t.TempDir(), "provider.sqlite3"), "request_timeout_seconds": 3, "recovery_timeout_seconds": 2}
	raw, _ := json.Marshal(cfg)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, python, filepath.Join(source, "tests", "ls26_speech_contract.py"))
	cmd.Dir = source
	cmd.Env = append(os.Environ(), "PYTHONPATH="+source, "IMPO_TEST_CONTRACT_CONFIG="+string(raw), "IMPO_LIFELIKE_NETWORK_TOKEN="+ls26TestToken)
	if s.currentAudioEpoch() == 0 {
		cmd.Env = append(cmd.Env, "IMPO_TEST_CONTRACT_EXPECT_COLD_IDLE=1")
	}
	type completed struct {
		output []byte
		err    error
	}
	done := make(chan completed, 1)
	go func() { out, err := cmd.CombinedOutput(); done <- completed{out, err} }()
	select {
	case text := <-texts:
		if text != "连接成功" {
			t.Fatal("literal changed")
		}
	case result := <-done:
		t.Fatalf("early Python exit %v %s", result.err, result.output)
	case <-ctx.Done():
		t.Fatal("no synthesis")
	}
	_ = media.conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	start := media.readJSON(t)
	expectAction(t, start, "pcm_stream")
	opcode, _ := media.readFrame(t)
	if opcode != 2 {
		t.Fatal("missing PCM")
	}
	expectAction(t, media.readJSON(t), "pcm_stream")
	var id string
	until := time.Now().Add(time.Second)
	for time.Now().Before(until) {
		store.mu.Lock()
		for key := range store.records {
			id = key
		}
		store.mu.Unlock()
		if id != "" {
			break
		}
		time.Sleep(time.Millisecond)
	}
	op := waitVoiceOperation(t, store, id, func(op ls26control.Operation) bool { return op.Speech != nil && speechTrue(op.Speech.LocalStreamSent) })
	s.handleRobotPlayback(robot.AIUIAction{Transport: "media", State: "completed", DeliveryID: op.Speech.DeliveryID, ControlSessionID: s.ID, MediaEpoch: op.MediaEpoch, PlaybackGeneration: op.Speech.PlaybackGeneration})
	result := <-done
	if result.err != nil {
		t.Fatalf("Python contract %v\n%s", result.err, result.output)
	}
	t.Log(string(result.output))
	store.mu.Lock()
	count := len(store.records)
	store.mu.Unlock()
	if count != 1 {
		t.Fatalf("expected one operation got %d", count)
	}
	if s.coordinatorSnapshot().AudioEpoch != canonicalAudio {
		t.Fatal("Python external request invented canonical ASR input")
	}
	if s.coordinatorSnapshot().SessionState != logicalState || s.sessionGeneration.Load() != sessionGeneration {
		t.Fatal("Python output changed the listening lifecycle or advertised generation")
	}
	select {
	case <-texts:
		t.Fatal("duplicate synthesis")
	default:
	}
}
