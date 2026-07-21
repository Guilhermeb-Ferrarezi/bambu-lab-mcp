# bambu-lab-mcp

Servidor MCP (Model Context Protocol) pra monitorar e controlar uma impressora
3D Bambu Lab (testado numa A1) pelo Claude ou qualquer cliente MCP.

## O que faz

| Tool | O que faz | Transporte |
|---|---|---|
| `bambu_status` | Estado, progresso, temperaturas, tempo restante | Nuvem — funciona de qualquer rede |
| `bambu_pause` | Pausa a impressão em andamento | LAN — só na mesma rede da impressora |
| `bambu_resume` | Retoma impressão pausada | LAN |
| `bambu_stop` | Cancela a impressão (irreversível, exige `confirm: true`) | LAN |
| `bambu_print_file` | Inicia impressão de um `.gcode.3mf` já no cartão SD (exige `confirm: true`) | LAN |

## Por que dois transportes

A ideia óbvia seria fazer tudo pela nuvem (`us.mqtt.bambulab.com`), que
funciona de qualquer lugar. **Leitura funciona assim.** Escrita, não —
testamos exaustivamente (payload correto, QoS certo, comando assinado com
certificado X.509) e a impressora **ignora silenciosamente** qualquer comando
de escrita vindo do relay de nuvem, sem erro nenhum. Não achamos forma de
contornar isso — parece ser filtro deliberado da Bambu no lado do servidor
deles, não bug de payload.

**Escrita só funciona local** (MQTT direto no IP da impressora, porta 8883,
usuário `bblp` + código de acesso da tela) — e só com **Developer Mode**
ligado (`Configurações → Somente LAN → Modo de Desenvolvedor`). Com esse modo
desligado, o comando é aceito pela conexão mas a impressora não faz nada — de
novo, sem erro. É a causa mais comum de "meu comando MQTT não faz nada" nas
issues da comunidade (ex.: [bambulabs_api#165](https://github.com/BambuTools/bambulabs_api/issues/165)).

Ou seja: dá pra monitorar de qualquer lugar, mas controlar só estando na
mesma rede — e com Developer Mode ligado.

## Sobre o certificado X.509 (não precisa dele)

Em jan/2025 a Bambu adicionou um "Authorization Control System" que passou a
exigir comandos assinados com certificado X.509 pra controle local, quebrando
ferramentas de terceiros da noite pro dia. A comunidade extraiu o certificado
usado pelo app oficial "Bambu Connect"
([Hackaday, jan/2025](https://hackaday.com/2025/01/19/bambu-connects-authentication-x-509-certificate-and-private-key-extracted/))
pra assinar comando por fora.

Testamos os dois caminhos nessa impressora: **com** esse certificado (que já
está vencido desde 12/12/2025) e **sem** nenhum. Nenhum dos dois fez o
`pause` funcionar — só funcionou depois de ligar o Developer Mode, e aí
funcionou **sem precisar de certificado nenhum**. Por isso esse repo não usa
X.509 pra nada: pra quem já tem Developer Mode ligado (o caminho suportado
pela própria Bambu, ainda que sem suporte oficial), é desnecessário.

## Configuração

Variáveis de ambiente:

| Variável | De onde vem | Pra quê |
|---|---|---|
| `BAMBU_DEVICE_ID` | Serial da impressora (tela → Dispositivo) | Tópico MQTT (`device/{id}/...`) — nuvem e LAN |
| `BAMBU_USER_ID` | `uid` da conta Bambu (`GET /v1/design-user-service/my/preference` com o token) | `bambu_status` (nuvem) |
| `BAMBU_ACCESS_TOKEN` | Token da conta Bambu (login em bambulab.com, capturar cookie `token`) | `bambu_status` (nuvem) |
| `BAMBU_LAN_HOST` | IP local da impressora (tela → Rede) | `bambu_pause/resume/stop/print_file` |
| `BAMBU_LAN_ACCESS_CODE` | Código de acesso (tela → Somente LAN) | idem |

Cada par (nuvem / LAN) é independente — sem `BAMBU_USER_ID`/`BAMBU_ACCESS_TOKEN`
só as tools de LAN ficam disponíveis, e vice-versa.

**Pré-requisito pra escrita**: Developer Mode ligado na impressora
(`Configurações → Somente LAN → Modo de Desenvolvedor`). Sem isso, `pause`
etc. retornam erro de timeout — não é bug, é a impressora ignorando o
comando mesmo (ver acima).

## Rodando

```bash
go build -o bambu-lab-mcp .
BAMBU_DEVICE_ID=... BAMBU_USER_ID=... BAMBU_ACCESS_TOKEN=... \
BAMBU_LAN_HOST=192.168.1.x BAMBU_LAN_ACCESS_CODE=... \
./bambu-lab-mcp
```

Fala MCP via stdio — registra como qualquer outro servidor MCP local
(`claude mcp add` ou editando `mcpServers` na config do cliente).

## Enviar um arquivo (`bambu_print_file`)

Esse servidor **não faz upload** de arquivo novo — só inicia a impressão de
algo que já está no cartão SD. Pra subir um `.gcode.3mf`, use FTPS
(porta 990, TLS **implícito** — não confundir com `AUTH TLS` explícito do
`ftplib.FTP_TLS` padrão; a Bambu faz handshake TLS já na conexão). Exemplo em
Python:

```python
import ftplib, ssl

class ImplicitFTP_TLS(ftplib.FTP_TLS):
    def __init__(self, *a, **kw):
        super().__init__(*a, **kw)
        self._sock = None
    @property
    def sock(self): return self._sock
    @sock.setter
    def sock(self, v):
        if v is not None and not isinstance(v, ssl.SSLSocket):
            v = self.context.wrap_socket(v)
        self._sock = v

ftp = ImplicitFTP_TLS()
ftp.context.check_hostname = False
ftp.context.verify_mode = ssl.CERT_NONE
ftp.connect(host, 990, timeout=15)
ftp.login("bblp", access_code)
ftp.prot_p()
with open("modelo.gcode.3mf", "rb") as f:
    try:
        ftp.storbinary("STOR modelo.gcode.3mf", f)
    except (TimeoutError, ftplib.error_temp):
        pass  # firmware nao responde ao close_notify do TLS; upload ja completou
```

O arquivo precisa ser um `.gcode.3mf` (3mf **já fatiado**, com o g-code
embutido) — não um `.stl`/`.3mf` cru. Fatie com qualquer slicer compatível
com Bambu (OrcaSlicer, Bambu Studio) usando o perfil de máquina certo
(`Bambu Lab A1`, etc.) antes de enviar.

## Limitações conhecidas

- **`bambu_print_file` não faz upload** — o arquivo precisa já estar no
  cartão SD (ver acima).
- **Sem suporte a G-code arbitrário** — só os comandos estruturados
  (`pause`/`resume`/`stop`/`project_file`). Enviar G-code cru é possível no
  protocolo (`print.gcode_line`) mas não está implementado aqui de propósito
  — é a forma mais fácil de travar a impressora com um comando errado.
- **Sem mapeamento de cor por peça** — `bambu_print_file` aceita
  `ams_mapping`, mas escolher a cor certa ainda é responsabilidade de quem
  fatiou o arquivo.
- Testado só numa **A1**. Deve funcionar em P1/X1 (mesmo protocolo,
  [OpenBambuAPI](https://github.com/Doridian/OpenBambuAPI)), mas não testamos.

## Créditos / referências

- [Doridian/OpenBambuAPI](https://github.com/Doridian/OpenBambuAPI) — documentação de protocolo MQTT/FTPS usada de base aqui.
- [BambuTools/bambulabs_api](https://github.com/BambuTools/bambulabs_api) — referência de comandos e comportamento observado.
- [schwarztim/bambu-mcp](https://github.com/schwarztim/bambu-mcp) — MCP de referência mais completo (25 tools, câmera, AMS); usamos como fonte pra entender `project_file`/certificado antes de decidir não precisar do certificado.
