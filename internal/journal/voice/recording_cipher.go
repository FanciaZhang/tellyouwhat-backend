package voice

import (
	"encoding/binary"
	"fmt"
	"io"
)

type RecordingCipher interface {
	Encrypt(plaintext, aad []byte) (ciphertext, nonce []byte, err error)
	Decrypt(ciphertext, nonce, aad []byte) ([]byte, error)
}

const recordingChunkSize = 64 << 10

type recordingChunkReader struct {
	source io.Reader
	cipher RecordingCipher
	scope  string
	offset int64
	chunk  []byte
}

func (r *recordingChunkReader) Read(target []byte) (int, error) {
	if len(r.chunk) == 0 {
		header := make([]byte, 16)
		if _, err := io.ReadFull(r.source, header); err != nil {
			return 0, err
		}
		length := binary.BigEndian.Uint32(header[:4])
		if length < 17 || length > recordingChunkSize+16 {
			return 0, ErrInvalid
		}
		ciphertext := make([]byte, length)
		if _, err := io.ReadFull(r.source, ciphertext); err != nil {
			return 0, err
		}
		chunk, err := r.cipher.Decrypt(ciphertext, header[4:], recordingChunkScope(r.scope, r.offset))
		if err != nil || len(chunk) == 0 || len(chunk) > recordingChunkSize {
			return 0, ErrInvalid
		}
		r.chunk = chunk
		r.offset += int64(len(chunk))
	}
	n := copy(target, r.chunk)
	r.chunk = r.chunk[n:]
	return n, nil
}

func recordingChunkScope(scope string, offset int64) []byte {
	return fmt.Appendf(nil, "journal-recording-audio:%s:%d", scope, offset)
}

func writeRecordingAudio(dst io.Writer, src io.Reader, cipher RecordingCipher, scope string) (int64, error) {
	if cipher == nil {
		return io.Copy(dst, src)
	}
	buffer := make([]byte, recordingChunkSize)
	var offset int64
	for {
		n, err := io.ReadFull(src, buffer)
		if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
			return offset, err
		}
		if n == 0 {
			return offset, nil
		}
		ciphertext, nonce, sealErr := cipher.Encrypt(buffer[:n], recordingChunkScope(scope, offset))
		if sealErr != nil {
			return offset, sealErr
		}
		if len(nonce) != 12 || len(ciphertext) != n+16 {
			return offset, ErrInvalid
		}
		header := binary.BigEndian.AppendUint32(nil, uint32(len(ciphertext)))
		if _, err := dst.Write(append(header, nonce...)); err != nil {
			return offset, err
		}
		if _, err := dst.Write(ciphertext); err != nil {
			return offset, err
		}
		offset += int64(n)
		if n < len(buffer) {
			return offset, nil
		}
	}
}
