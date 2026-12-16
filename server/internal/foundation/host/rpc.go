package host

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

const (
	frameHeaderSize = 4
	maxFrameSize    = 8 << 20
)

var (
	errFrameTooLarge = errors.New("host: frame 超過 8MiB 上限")
	errEmptyFrame    = errors.New("host: frame 長度為 0")
)

// ReadFrame 讀取 4-byte 大端序長度前綴的 JSON frame 並反序列化到 out。
// 連線正常結束時回傳 io.EOF；長度前綴或內容被截斷時回傳 io.ErrUnexpectedEOF。
// 呼叫端負責在傳入的 net.Conn 上設定 deadline，本函式不記錄 frame 內容。
func ReadFrame(r io.Reader, out any) error {
	if r == nil {
		return errors.New("host: ReadFrame 需要非空的 reader")
	}
	if out == nil {
		return errors.New("host: ReadFrame 需要非空的輸出指標")
	}

	var header [frameHeaderSize]byte
	if _, err := io.ReadFull(r, header[:]); err != nil {
		if errors.Is(err, io.EOF) {
			return err
		}
		return fmt.Errorf("host: 讀取 frame 長度: %w", err)
	}

	size := binary.BigEndian.Uint32(header[:])
	if size == 0 {
		return errEmptyFrame
	}
	if size > maxFrameSize {
		return fmt.Errorf("%w: %d", errFrameTooLarge, size)
	}

	payload := make([]byte, size)
	if _, err := io.ReadFull(r, payload); err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return fmt.Errorf("host: 讀取 frame 內容（%d bytes）: %w", size, io.ErrUnexpectedEOF)
		}
		return fmt.Errorf("host: 讀取 frame 內容: %w", err)
	}
	if err := json.Unmarshal(payload, out); err != nil {
		return fmt.Errorf("host: 解析 frame JSON: %w", err)
	}
	return nil
}

// WriteFrame 將 value 序列化為 JSON，並以 4-byte 大端序長度前綴寫出。
// 序列化結果超過 8MiB 時不寫出任何 bytes。本函式不記錄 frame 內容。
func WriteFrame(w io.Writer, value any) error {
	if w == nil {
		return errors.New("host: WriteFrame 需要非空的 writer")
	}
	payload, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("host: 序列化 frame: %w", err)
	}
	if len(payload) > maxFrameSize {
		return fmt.Errorf("%w: %d", errFrameTooLarge, len(payload))
	}

	buf := make([]byte, frameHeaderSize+len(payload))
	binary.BigEndian.PutUint32(buf[:frameHeaderSize], uint32(len(payload)))
	copy(buf[frameHeaderSize:], payload)
	if err := writeAll(w, buf); err != nil {
		return fmt.Errorf("host: 寫入 frame: %w", err)
	}
	return nil
}

func writeAll(w io.Writer, data []byte) error {
	for len(data) > 0 {
		n, err := w.Write(data)
		if err != nil {
			return err
		}
		if n <= 0 {
			return io.ErrShortWrite
		}
		data = data[n:]
	}
	return nil
}
