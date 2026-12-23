package modao

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

func spawnNativeWorker(ctx context.Context, assets NativeGLAssets, bundle FusionCoreBundle, defaultFonts DefaultFontBundle, fileKey, docPath string) (*nativeWorker, int64, error) {
	cmd := exec.Command(assets.NodeBin, "--no-wasm-tier-up", "--max-semi-space-size=4", "--expose-gc", assets.WorkerScript)
	cmd.Env = append(os.Environ(), "MODAO_NATIVE_GL_ADDON="+assets.AddonPath)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, 0, err
	}
	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		return nil, 0, err
	}
	stderrBuf := &cappedBuffer{limit: 32 << 10}
	w := &nativeWorker{
		docKey:  fileKey + "|" + docPath,
		fileKey: fileKey,
		docPath: docPath,
		cmd:     cmd,
		stdin:   stdin,
		stdout:  bufio.NewReaderSize(stdoutPipe, 256<<10),
		stderr:  stderrBuf,
	}
	w.touch(time.Now())
	cmd.Stderr = stderrBuf
	if err := cmd.Start(); err != nil {
		return nil, 0, fmt.Errorf("启动原生渲染进程失败：%w", err)
	}

	// 1. Wait for {"event":"ready", ...}
	readyMsg, err := w.readLineJSON(ctx)
	if err != nil {
		w.kill()
		return nil, 0, fmt.Errorf("原生渲染进程未就绪：%w（stderr=%s）", err, strings.TrimSpace(w.stderr.String()))
	}
	if ev, _ := readyMsg["event"].(string); ev != "ready" {
		w.kill()
		return nil, 0, fmt.Errorf("原生渲染进程握手异常：%v", readyMsg)
	}
	w.renderer, _ = readyMsg["renderer"].(string)

	// 2. Load document into FusionCore.wasm (with default CJK + UI fonts for v3.0.10 NovaText handshake)
	id := w.nextID.Add(1)
	loadPayload := map[string]any{
		"id":      id,
		"cmd":     "load_doc",
		"fileKey": fileKey,
		"docPath": docPath,
		"wasmJs":  bundle.JSPath,
		"wasmBin": bundle.WASMPath,
	}
	if defaultFonts.DefaultPath != "" {
		loadPayload["defaultFont"] = defaultFonts.DefaultPath
	}
	if defaultFonts.UIPath != "" {
		loadPayload["uiFont"] = defaultFonts.UIPath
	}
	if err := w.writeJSON(loadPayload); err != nil {
		w.kill()
		return nil, 0, err
	}
	resp, err := w.readLineJSON(ctx)
	if err != nil {
		w.kill()
		return nil, 0, fmt.Errorf("FusionCore 加载文档失败：%w（stderr=%s）", err, strings.TrimSpace(w.stderr.String()))
	}
	if ok, _ := resp["ok"].(bool); !ok {
		errMsg, _ := resp["error"].(string)
		w.kill()
		return nil, 0, fmt.Errorf("FusionCore 加载文档失败：%s", errMsg)
	}
	bootMS := int64(0)
	if f, ok := resp["bootMs"].(float64); ok {
		bootMS = int64(f)
	}
	w.touch(time.Now())
	return w, bootMS, nil
}

func (w *nativeWorker) writeJSON(v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	_, err = w.stdin.Write(raw)
	if err != nil {
		w.markDead()
	}
	return err
}

func (w *nativeWorker) readLineJSON(ctx context.Context) (map[string]any, error) {
	type lineRes struct {
		line []byte
		err  error
	}
	ch := make(chan lineRes, 1)
	go func() {
		b, err := w.stdout.ReadBytes('\n')
		ch <- lineRes{line: b, err: err}
	}()
	select {
	case <-ctx.Done():
		w.kill()
		return nil, ctx.Err()
	case res := <-ch:
		if res.err != nil {
			w.markDead()
			return nil, res.err
		}
		var obj map[string]any
		if err := json.Unmarshal(bytes.TrimSpace(res.line), &obj); err != nil {
			w.markDead()
			return nil, fmt.Errorf("解析渲染进程 JSON 失败：%w", err)
		}
		return obj, nil
	}
}

func (w *nativeWorker) shutdown() {
	if w == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.isDead() && w.stdin != nil {
		_ = w.writeJSON(map[string]any{"id": w.nextID.Add(1), "cmd": "shutdown"})
		_ = w.stdin.Close()
	}
	w.markDead()
	if w.cmd != nil && w.cmd.Process != nil {
		done := make(chan struct{})
		go func() {
			_ = w.cmd.Wait()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(1500 * time.Millisecond):
			_ = w.cmd.Process.Kill()
			<-done
		}
	}
}

func (w *nativeWorker) kill() {
	if w == nil {
		return
	}
	w.markDead()
	if w.stdin != nil {
		_ = w.stdin.Close()
	}
	if w.cmd != nil && w.cmd.Process != nil {
		_ = w.cmd.Process.Kill()
		_ = w.cmd.Wait()
	}
}
