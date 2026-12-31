package perf

import (
	"context"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log"
	"time"

	"github.com/quic-go/quic-go"
)

type Result struct {
	Type            string  `json:"type"`
	KeyExchange     string  `json:"keyExchange,omitempty"`
	CipherSuite     string  `json:"cipherSuite,omitempty"`
	TimeSeconds     float64 `json:"timeSeconds"`
	UploadBytes     uint64  `json:"uploadBytes"`
	UploadSeconds   float64 `json:"uploadSeconds,omitzero"`
	DownloadBytes   uint64  `json:"downloadBytes"`
	DownloadSeconds float64 `json:"downloadSeconds,omitzero"`
}

var dialConnectIP = func(context.Context, *quic.Conn) (io.ReadWriteCloser, error) {
	return nil, errors.New("built without -tags connectip")
}

func RunClient(addr string, connectIP bool, uploadBytes, downloadBytes uint64, keyLogFile io.Writer, measurements chan<- any) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	alpn := ALPN
	if connectIP {
		alpn = "h3"
	}
	conn, err := quic.DialAddr(
		ctx,
		addr,
		&tls.Config{
			InsecureSkipVerify: true,
			NextProtos:         []string{alpn},
			CurvePreferences:   curvePreferences,
			KeyLogWriter:       keyLogFile,
		},
		config,
	)
	if err != nil {
		return err
	}
	defer conn.CloseWithError(quic.ApplicationErrorCode(quic.NoError), "")

	var str io.ReadWriteCloser
	if connectIP {
		str, err = dialConnectIP(ctx, conn)
	} else {
		str, err = conn.OpenStream()
	}
	if err != nil {
		return err
	}
	start := time.Now()
	uploadTook, downloadTook, err := transfer(str, uploadBytes, downloadBytes, measurements)
	took := time.Since(start)
	// Close the connection before logging the statistics, so that they're final.
	conn.CloseWithError(quic.ApplicationErrorCode(quic.NoError), "")
	log.Printf("connection stats: %+v", conn.ConnectionStats())
	if err != nil {
		return err
	}
	log.Printf("uploaded %s: %.2fs (%s)", formatBytes(uploadBytes), uploadTook.Seconds(), formatBandwidth(uploadBytes, uploadTook))
	log.Printf("downloaded %s: %.2fs (%s)", formatBytes(downloadBytes), downloadTook.Seconds(), formatBandwidth(downloadBytes, downloadTook))
	tlsState := conn.ConnectionState().TLS
	measurements <- Result{
		TimeSeconds:     took.Seconds(),
		Type:            "final",
		KeyExchange:     tlsState.CurveID.String(),
		CipherSuite:     tls.CipherSuiteName(tlsState.CipherSuite),
		UploadBytes:     uploadBytes,
		UploadSeconds:   uploadTook.Seconds(),
		DownloadBytes:   downloadBytes,
		DownloadSeconds: downloadTook.Seconds(),
	}
	return nil
}

func transfer(str io.ReadWriteCloser, uploadBytes, downloadBytes uint64, measurements chan<- any) (uploadTook, downloadTook time.Duration, err error) {
	b := make([]byte, 8)
	binary.BigEndian.PutUint64(b, downloadBytes)
	if _, err := str.Write(b); err != nil {
		return 0, 0, err
	}

	// upload data
	b = make([]byte, 16*1024)
	uploadStart := time.Now()

	lastReportTime := time.Now()
	lastReportWrite := uint64(0)

	for uploadBytes > 0 {
		now := time.Now()
		if now.Sub(lastReportTime) >= time.Second {
			measurements <- Result{
				TimeSeconds: now.Sub(lastReportTime).Seconds(),
				UploadBytes: lastReportWrite,
				Type:        "intermediary",
			}

			lastReportTime = now
			lastReportWrite = 0
		}

		if uploadBytes < uint64(len(b)) {
			b = b[:uploadBytes]
		}
		n, err := str.Write(b)
		if err != nil {
			return 0, 0, err
		}
		uploadBytes -= uint64(n)
		lastReportWrite += uint64(n)
	}

	if err := str.Close(); err != nil {
		return 0, 0, err
	}
	uploadTook = time.Since(uploadStart)

	// download data
	b = b[:cap(b)]
	remaining := downloadBytes
	downloadStart := time.Now()

	lastReportTime = time.Now()
	lastReportRead := uint64(0)

	for {
		now := time.Now()
		if now.Sub(lastReportTime) >= time.Second {
			measurements <- Result{
				TimeSeconds:   now.Sub(lastReportTime).Seconds(),
				DownloadBytes: lastReportRead,
				Type:          "intermediary",
			}

			lastReportTime = now
			lastReportRead = 0
		}

		n, err := str.Read(b)
		if uint64(n) > remaining {
			return 0, 0, fmt.Errorf("server sent more data than expected, expected %d, got %d", downloadBytes, downloadBytes-remaining+uint64(n))
		}
		remaining -= uint64(n)
		lastReportRead += uint64(n)
		if err != nil {
			if errors.Is(err, io.EOF) {
				if remaining == 0 {
					break
				}
				return 0, 0, fmt.Errorf("server didn't send enough data, expected %d, got %d", downloadBytes, downloadBytes-remaining)
			}
			return 0, 0, err
		}
	}
	return uploadTook, time.Since(downloadStart), nil
}
