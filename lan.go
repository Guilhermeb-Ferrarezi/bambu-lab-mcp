package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"
)

// lanClient fala direto com a impressora na rede local (porta 8883, TLS com
// certificado self-signed — é a própria impressora, não um MITM). Único jeito
// que conseguimos fazer comando de ESCRITA funcionar de verdade: exige
// "Modo de Desenvolvedor" ligado na tela da impressora (Configurações →
// Somente LAN → Modo de Desenvolvedor). Sem isso, o comando é aceito pela
// conexão mas ignorado pela impressora (nem erro dá — ver README).
type lanClient struct {
	client   mqtt.Client
	deviceID string
	seq      atomic.Int64

	mu   sync.RWMutex
	last map[string]any
}

func newLANClient(host, accessCode, deviceID string) *lanClient {
	lc := &lanClient{deviceID: deviceID, last: map[string]any{}}

	opts := mqtt.NewClientOptions().
		AddBroker("tls://" + host + ":8883").
		SetUsername("bblp").
		SetPassword(accessCode).
		SetTLSConfig(&tls.Config{InsecureSkipVerify: true}). //nolint:gosec // cert self-signed da própria impressora na LAN, não é MITM
		SetClientID("bambu-lab-mcp-lan").
		SetAutoReconnect(true).
		SetConnectTimeout(10 * time.Second).
		SetOnConnectHandler(func(c mqtt.Client) {
			c.Subscribe("device/"+deviceID+"/report", 0, lc.onMessage)
		})

	lc.client = mqtt.NewClient(opts)
	return lc
}

func (lc *lanClient) connect() error {
	token := lc.client.Connect()
	if !token.WaitTimeout(10*time.Second) || token.Error() != nil {
		return fmt.Errorf("conectar na impressora via LAN: %w", token.Error())
	}
	return nil
}

func (lc *lanClient) onMessage(_ mqtt.Client, msg mqtt.Message) {
	var envelope struct {
		Print map[string]any `json:"print"`
	}
	if err := json.Unmarshal(msg.Payload(), &envelope); err != nil || envelope.Print == nil {
		return
	}
	lc.mu.Lock()
	for k, v := range envelope.Print {
		lc.last[k] = v
	}
	lc.mu.Unlock()
}

func (lc *lanClient) snapshot() map[string]any {
	lc.mu.RLock()
	defer lc.mu.RUnlock()
	out := make(map[string]any, len(lc.last))
	for k, v := range lc.last {
		out[k] = v
	}
	return out
}

// publishCommand manda um comando "print.<command>" pra impressora. Sem
// assinatura X.509 — Developer Mode dispensa completamente (ver README).
func (lc *lanClient) publishCommand(command string, extra map[string]any) error {
	body := map[string]any{
		"sequence_id": strconv.FormatInt(lc.seq.Add(1), 10),
		"command":     command,
		"param":       "",
	}
	for k, v := range extra {
		body[k] = v
	}
	payload, err := json.Marshal(map[string]any{"print": body})
	if err != nil {
		return err
	}
	token := lc.client.Publish("device/"+lc.deviceID+"/request", 1, false, payload)
	if !token.WaitTimeout(5 * time.Second) {
		return fmt.Errorf("timeout publicando comando %q", command)
	}
	return token.Error()
}

// printProjectFile inicia a impressão de um .gcode.3mf já presente no
// cartão SD (enviado antes via FTPS — ver README, seção "Enviar um arquivo").
// ams_mapping: índice = cor no arquivo, valor = slot do AMS (0-3) ou -1 pra
// bobina externa. Uma cor só, slot 0: []int{0}.
func (lc *lanClient) printProjectFile(ctx context.Context, file string, plate int, amsMapping []int) (map[string]any, error) {
	if plate < 1 {
		plate = 1
	}
	if amsMapping == nil {
		amsMapping = []int{0}
	}
	return lc.waitForStateTimeout(ctx, "project_file", map[string]any{
		"param":          fmt.Sprintf("Metadata/plate_%d.gcode", plate),
		"file":           file,
		"url":            "file:///sdcard/" + file,
		"subtask_name":   file,
		"project_id":     "0",
		"profile_id":     "0",
		"task_id":        "0",
		"subtask_id":     "0",
		"bed_type":       "auto",
		"bed_leveling":   true,
		"flow_cali":      true,
		"vibration_cali": true,
		"layer_inspect":  false,
		"timelapse":      false,
		"use_ams":        true,
		"ams_mapping":    amsMapping,
	}, "RUNNING", 60*time.Second) // leveling+aquecimento antes de RUNNING demora mais que pause/resume
}

// waitForState envia o comando e espera até 10s o gcode_state esperado
// aparecer no push assíncrono da impressora.
func (lc *lanClient) waitForState(ctx context.Context, command string, extra map[string]any, wantState string) (map[string]any, error) {
	return lc.waitForStateTimeout(ctx, command, extra, wantState, 10*time.Second)
}

func (lc *lanClient) waitForStateTimeout(ctx context.Context, command string, extra map[string]any, wantState string, timeout time.Duration) (map[string]any, error) {
	if err := lc.publishCommand(command, extra); err != nil {
		return nil, err
	}
	deadline := time.Now().Add(timeout)
	for {
		snap := lc.snapshot()
		if state, _ := snap["gcode_state"].(string); state == wantState {
			return snap, nil
		}
		if time.Now().After(deadline) {
			return snap, fmt.Errorf("comando %q enviado, mas estado não confirmou %q em %s (atual: %v) — Developer Mode está ligado na impressora?", command, wantState, timeout, snap["gcode_state"])
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(300 * time.Millisecond):
		}
	}
}
