package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sync"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"
)

// cloudClient fala com o broker MQTT oficial da Bambu na nuvem
// (us.mqtt.bambulab.com), o mesmo que o app Bambu Handy usa fora de casa.
// Funciona de qualquer rede, mas só serve pra LEITURA: comandos de escrita
// enviados por esse canal são silenciosamente ignorados pela impressora
// (ver README, seção "Por que dois transportes").
type cloudClient struct {
	client   mqtt.Client
	deviceID string

	mu   sync.RWMutex
	last map[string]any
}

func newCloudClient(userID, accessToken, deviceID string) *cloudClient {
	cc := &cloudClient{deviceID: deviceID, last: map[string]any{}}

	hostname, _ := os.Hostname()
	opts := mqtt.NewClientOptions().
		AddBroker("tls://us.mqtt.bambulab.com:8883").
		SetUsername("u_" + userID).
		SetPassword(accessToken).
		SetClientID("bambu-lab-mcp-" + deviceID + "-" + hostname).
		SetAutoReconnect(true).
		SetConnectTimeout(10 * time.Second).
		SetOnConnectHandler(func(c mqtt.Client) {
			c.Subscribe("device/"+deviceID+"/report", 0, cc.onMessage)
		})

	cc.client = mqtt.NewClient(opts)
	return cc
}

func (cc *cloudClient) connect() error {
	token := cc.client.Connect()
	if !token.WaitTimeout(10*time.Second) || token.Error() != nil {
		return fmt.Errorf("conectar na nuvem Bambu: %w", token.Error())
	}
	return nil
}

func (cc *cloudClient) onMessage(_ mqtt.Client, msg mqtt.Message) {
	var envelope struct {
		Print map[string]any `json:"print"`
	}
	if err := json.Unmarshal(msg.Payload(), &envelope); err != nil || envelope.Print == nil {
		return
	}
	cc.mu.Lock()
	for k, v := range envelope.Print {
		cc.last[k] = v
	}
	cc.mu.Unlock()
}

func (cc *cloudClient) snapshot() map[string]any {
	cc.mu.RLock()
	defer cc.mu.RUnlock()
	out := make(map[string]any, len(cc.last))
	for k, v := range cc.last {
		out[k] = v
	}
	return out
}

// status pede um snapshot completo ("pushall") e espera até 8s pelo primeiro
// push que contenha gcode_state (ou devolve o que já tinha em cache).
func (cc *cloudClient) status(ctx context.Context) (map[string]any, error) {
	payload, _ := json.Marshal(map[string]any{
		"pushing": map[string]any{
			"sequence_id": "0",
			"command":     "pushall",
			"version":     1,
			"push_target": 1,
		},
	})
	cc.client.Publish("device/"+cc.deviceID+"/request", 0, false, payload)

	deadline := time.Now().Add(8 * time.Second)
	for {
		snap := cc.snapshot()
		if _, ok := snap["gcode_state"]; ok || time.Now().After(deadline) {
			return snap, nil
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("cancelado: %w", ctx.Err())
		case <-time.After(200 * time.Millisecond):
		}
	}
}
