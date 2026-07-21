package main

import (
	"bufio"
	"crypto/tls"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"time"
)

// uploadFile envia um arquivo pro cartão SD da impressora via FTPS com TLS
// IMPLÍCITO na porta 990 (o handshake TLS acontece já na conexão, diferente
// do AUTH TLS explícito de um client FTP_TLS padrão — é por isso que esse
// código é feito à mão em vez de usar uma lib FTP genérica, que geralmente só
// suporta o modo explícito).
func uploadFile(host, accessCode, localPath, remoteName string) error {
	data, err := os.ReadFile(localPath)
	if err != nil {
		return fmt.Errorf("ler arquivo local: %w", err)
	}

	// ClientSessionCache compartilhado entre o canal de controle e o de dados:
	// FTPS exige retomar a MESMA sessão TLS no canal de dados (RFC 4217) —
	// sem isso, alguns servidores (incluindo o firmware da Bambu) aceitam a
	// conexão e o STOR, mas truncam/descartam os dados silenciosamente.
	tlsConf := &tls.Config{
		InsecureSkipVerify: true, //nolint:gosec // cert self-signed da própria impressora na LAN
		ClientSessionCache: tls.NewLRUClientSessionCache(1),
	}

	conn, err := tls.DialWithDialer(&net.Dialer{Timeout: 15 * time.Second}, "tcp", host+":990", tlsConf)
	if err != nil {
		return fmt.Errorf("conectar FTPS: %w", err)
	}
	defer conn.Close()

	r := bufio.NewReader(conn)
	if _, err := readResponse(r, "220"); err != nil {
		return fmt.Errorf("banner: %w", err)
	}

	if err := cmd(conn, r, "USER bblp", "331"); err != nil {
		return err
	}
	if err := cmd(conn, r, "PASS "+accessCode, "230"); err != nil {
		return fmt.Errorf("login (código de acesso errado?): %w", err)
	}
	if err := cmd(conn, r, "PBSZ 0", "200"); err != nil {
		return err
	}
	if err := cmd(conn, r, "PROT P", "200"); err != nil {
		return err
	}
	if err := cmd(conn, r, "TYPE I", "200"); err != nil {
		return err
	}

	pasvResp, err := cmdResp(conn, r, "PASV", "227")
	if err != nil {
		return fmt.Errorf("PASV: %w", err)
	}
	dataHost, dataPort, err := parsePASV(pasvResp)
	if err != nil {
		return err
	}

	dataConn, err := tls.DialWithDialer(&net.Dialer{Timeout: 15 * time.Second}, "tcp", fmt.Sprintf("%s:%d", dataHost, dataPort), tlsConf)
	if err != nil {
		return fmt.Errorf("conectar canal de dados: %w", err)
	}

	if err := writeCmd(conn, "STOR "+remoteName); err != nil {
		dataConn.Close()
		return err
	}
	if _, err := readResponse(r, "150"); err != nil {
		dataConn.Close()
		return fmt.Errorf("STOR recusado: %w", err)
	}

	if _, err := dataConn.Write(data); err != nil {
		dataConn.Close()
		return fmt.Errorf("enviar dados: %w", err)
	}
	dataConn.Close()

	// Firmware da Bambu às vezes não fecha a sessão de dados educadamente;
	// aceita 226 (sucesso) mas não trava se o socket cair antes de responder
	// — o arquivo já foi gravado nesse ponto.
	_, _ = readResponse(r, "226")
	writeCmd(conn, "QUIT")
	return nil
}

func writeCmd(conn net.Conn, line string) error {
	_, err := conn.Write([]byte(line + "\r\n"))
	return err
}

func readResponse(r *bufio.Reader, wantPrefix string) (string, error) {
	var last string
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return last, err
		}
		last = strings.TrimRight(line, "\r\n")
		// linha final de uma resposta multi-linha tem espaço depois do código;
		// linha de continuação tem hífen (ex: "150-").
		if len(last) >= 4 && last[3] == ' ' {
			break
		}
	}
	if !strings.HasPrefix(last, wantPrefix) {
		return last, fmt.Errorf("esperava %s, recebeu: %s", wantPrefix, last)
	}
	return last, nil
}

func cmd(conn net.Conn, r *bufio.Reader, line, wantPrefix string) error {
	_, err := cmdResp(conn, r, line, wantPrefix)
	return err
}

func cmdResp(conn net.Conn, r *bufio.Reader, line, wantPrefix string) (string, error) {
	if err := writeCmd(conn, line); err != nil {
		return "", err
	}
	return readResponse(r, wantPrefix)
}

// parsePASV extrai host:porta da resposta "227 Entering Passive Mode (h1,h2,h3,h4,p1,p2)".
func parsePASV(resp string) (string, int, error) {
	start := strings.Index(resp, "(")
	end := strings.Index(resp, ")")
	if start == -1 || end == -1 || end <= start {
		return "", 0, fmt.Errorf("resposta PASV inesperada: %s", resp)
	}
	parts := strings.Split(resp[start+1:end], ",")
	if len(parts) != 6 {
		return "", 0, fmt.Errorf("resposta PASV inesperada: %s", resp)
	}
	host := strings.Join(parts[0:4], ".")
	p1, err1 := strconv.Atoi(parts[4])
	p2, err2 := strconv.Atoi(parts[5])
	if err1 != nil || err2 != nil {
		return "", 0, fmt.Errorf("porta PASV inválida: %s", resp)
	}
	return host, p1*256 + p2, nil
}
