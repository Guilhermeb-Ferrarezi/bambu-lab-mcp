package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func getenv(key string) string { return os.Getenv(key) }

type emptyInput struct{}

func main() {
	cloudUserID := getenv("BAMBU_USER_ID")
	cloudToken := getenv("BAMBU_ACCESS_TOKEN")
	deviceID := getenv("BAMBU_DEVICE_ID")
	lanHost := getenv("BAMBU_LAN_HOST")
	lanAccessCode := getenv("BAMBU_LAN_ACCESS_CODE")

	if deviceID == "" {
		fmt.Fprintln(os.Stderr, "BAMBU_DEVICE_ID é obrigatório")
		os.Exit(1)
	}

	var cloud *cloudClient
	if cloudUserID != "" && cloudToken != "" {
		cloud = newCloudClient(cloudUserID, cloudToken, deviceID)
		if err := cloud.connect(); err != nil {
			fmt.Fprintln(os.Stderr, "aviso: falha ao conectar na nuvem, bambu_status fica indisponível:", err)
			cloud = nil
		}
	} else {
		fmt.Fprintln(os.Stderr, "aviso: BAMBU_USER_ID/BAMBU_ACCESS_TOKEN ausentes — bambu_status desabilitada")
	}

	var lan *lanClient
	if lanHost != "" && lanAccessCode != "" {
		lan = newLANClient(lanHost, lanAccessCode, deviceID)
		if err := lan.connect(); err != nil {
			fmt.Fprintln(os.Stderr, "aviso: falha ao conectar na LAN, tools de escrita ficam indisponíveis:", err)
			lan = nil
		}
	} else {
		fmt.Fprintln(os.Stderr, "aviso: BAMBU_LAN_HOST/BAMBU_LAN_ACCESS_CODE ausentes — tools de escrita desabilitadas")
	}

	server := mcp.NewServer(&mcp.Implementation{Name: "bambu-lab-mcp", Version: "1.0.0"}, nil)

	mcp.AddTool(server, &mcp.Tool{
		Name: "bambu_status",
		Description: "Status atual da impressora Bambu Lab (via nuvem — funciona de qualquer rede): estado, " +
			"progresso, temperaturas do bico/mesa e tempo restante. Só leitura.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, _ emptyInput) (*mcp.CallToolResult, any, error) {
		if cloud == nil {
			return errResult("bambu_status indisponível: configure BAMBU_USER_ID/BAMBU_ACCESS_TOKEN/BAMBU_DEVICE_ID."), nil, nil
		}
		snap, err := cloud.status(ctx)
		if err != nil {
			return errResult(err.Error()), nil, nil
		}
		b, _ := json.Marshal(map[string]any{
			"state":              snap["gcode_state"],
			"progress_percent":   snap["mc_percent"],
			"nozzle_temp_c":      snap["nozzle_temper"],
			"bed_temp_c":         snap["bed_temper"],
			"time_remaining_min": snap["mc_remaining_time"],
		})
		return textResult(string(b)), nil, nil
	})

	mcp.AddTool(server, &mcp.Tool{
		Name: "bambu_pause",
		Description: "Pausa a impressão em andamento. SÓ FUNCIONA se este processo estiver rodando na mesma rede " +
			"local da impressora com Developer Mode ligado (ver README). Reversível — use bambu_resume.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, _ emptyInput) (*mcp.CallToolResult, any, error) {
		if lan == nil {
			return errResult(lanUnavailableMsg), nil, nil
		}
		snap, err := lan.waitForState(ctx, "pause", nil, "PAUSE")
		if err != nil {
			return errResult(err.Error()), nil, nil
		}
		return textResult(fmt.Sprintf(`{"ok":true,"state":%q}`, snap["gcode_state"])), nil, nil
	})

	mcp.AddTool(server, &mcp.Tool{
		Name:        "bambu_resume",
		Description: "Retoma uma impressão pausada. Mesma restrição de rede local do bambu_pause.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, _ emptyInput) (*mcp.CallToolResult, any, error) {
		if lan == nil {
			return errResult(lanUnavailableMsg), nil, nil
		}
		snap, err := lan.waitForState(ctx, "resume", nil, "RUNNING")
		if err != nil {
			return errResult(err.Error()), nil, nil
		}
		return textResult(fmt.Sprintf(`{"ok":true,"state":%q}`, snap["gcode_state"])), nil, nil
	})

	mcp.AddTool(server, &mcp.Tool{
		Name: "bambu_stop",
		Description: "CANCELA a impressão em andamento — IRREVERSÍVEL, perde progresso e material. Mesma " +
			"restrição de rede local. Exige confirm=true.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in confirmInput) (*mcp.CallToolResult, any, error) {
		if lan == nil {
			return errResult(lanUnavailableMsg), nil, nil
		}
		if !in.Confirm {
			return errResult("chame de novo com confirm=true — isso cancela a impressão em andamento e não dá pra desfazer."), nil, nil
		}
		if err := lan.publishCommand("stop", nil); err != nil {
			return errResult(err.Error()), nil, nil
		}
		return textResult(`{"ok":true}`), nil, nil
	})

	mcp.AddTool(server, &mcp.Tool{
		Name: "bambu_upload_file",
		Description: "Envia um arquivo .gcode.3mf (já fatiado) do disco local pro cartão SD da impressora via " +
			"FTPS. Mesma restrição de rede local. Não inicia a impressão — use bambu_print_file depois.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in uploadFileInput) (*mcp.CallToolResult, any, error) {
		if lanHost == "" || lanAccessCode == "" {
			return errResult(lanUnavailableMsg), nil, nil
		}
		if in.LocalPath == "" {
			return errResult("informe local_path: caminho do .gcode.3mf nesta máquina."), nil, nil
		}
		remoteName := in.RemoteName
		if remoteName == "" {
			remoteName = filepath.Base(in.LocalPath)
		}
		if err := uploadFile(lanHost, lanAccessCode, in.LocalPath, remoteName); err != nil {
			return errResult(err.Error()), nil, nil
		}
		return textResult(fmt.Sprintf(`{"ok":true,"remote_name":%q}`, remoteName)), nil, nil
	})

	mcp.AddTool(server, &mcp.Tool{
		Name: "bambu_print_file",
		Description: "Inicia a impressão de um .gcode.3mf JÁ enviado antes pro cartão SD (via FTPS — ver README). " +
			"Mesma restrição de rede local. Gasta material e tempo de máquina. Exige confirm=true.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in printFileInput) (*mcp.CallToolResult, any, error) {
		if lan == nil {
			return errResult(lanUnavailableMsg), nil, nil
		}
		if in.File == "" {
			return errResult("informe o nome do arquivo .gcode.3mf já enviado ao cartão SD."), nil, nil
		}
		if !in.Confirm {
			return errResult("chame de novo com confirm=true — isso inicia uma impressão de verdade, gastando material e tempo de máquina."), nil, nil
		}
		plate := in.Plate
		if plate == 0 {
			plate = 1
		}
		amsMapping := in.AmsMapping
		if amsMapping == nil {
			amsMapping = []int{0}
		}
		snap, err := lan.printProjectFile(ctx, in.File, plate, amsMapping)
		if err != nil {
			return errResult(err.Error()), nil, nil
		}
		return textResult(fmt.Sprintf(`{"ok":true,"state":%q}`, snap["gcode_state"])), nil, nil
	})

	if err := server.Run(context.Background(), &mcp.StdioTransport{}); err != nil {
		fmt.Fprintln(os.Stderr, "erro fatal:", err)
		os.Exit(1)
	}
}

const lanUnavailableMsg = "tool de escrita indisponível: configure BAMBU_LAN_HOST/BAMBU_LAN_ACCESS_CODE e rode " +
	"este processo na mesma rede da impressora, com Developer Mode ligado (ver README)."

type confirmInput struct {
	Confirm bool `json:"confirm" jsonschema:"precisa ser true — confirmação explícita de uma ação irreversível"`
}

type printFileInput struct {
	File       string `json:"file" jsonschema:"nome do .gcode.3mf no cartão SD da impressora"`
	Plate      int    `json:"plate,omitempty" jsonschema:"número do plate dentro do 3mf (padrão 1)"`
	AmsMapping []int  `json:"ams_mapping,omitempty" jsonschema:"slot do AMS por cor do arquivo (índice=cor, valor=slot 0-3 ou -1 pra bobina externa); padrão [0]"`
	Confirm    bool   `json:"confirm" jsonschema:"precisa ser true — confirmação explícita, inicia uma impressão de verdade"`
}

type uploadFileInput struct {
	LocalPath  string `json:"local_path" jsonschema:"caminho do .gcode.3mf nesta máquina (onde o servidor MCP roda)"`
	RemoteName string `json:"remote_name,omitempty" jsonschema:"nome do arquivo no cartão SD (padrão: mesmo nome do arquivo local)"`
}

func textResult(text string) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}
}

func errResult(msg string) *mcp.CallToolResult {
	return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: msg}}}
}
