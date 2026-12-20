package conversations

import (
	"bytes"
	"errors"
	"io"
	"os"
	"time"
)

// records contains complete newline-terminated records validated by the caller.
// One fsync makes the whole successful append durable. A crash during Write may
// retain a complete prefix; recovery discards only an unterminated final record.
func (s *Store) appendJournalRecords(path string, records []byte) error {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|os.O_APPEND, 0600)
	if err != nil {
		return err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if info.Size() > 0 {
		last := []byte{0}
		if _, err := file.ReadAt(last, info.Size()-1); err != nil {
			return err
		}
		if last[0] != '\n' {
			end := info.Size()
			boundary := int64(0)
			buffer := make([]byte, 64<<10)
			for end > 0 {
				start := max(int64(0), end-int64(len(buffer)))
				part := buffer[:end-start]
				if _, err := file.ReadAt(part, start); err != nil && !errors.Is(err, io.EOF) {
					return err
				}
				if i := bytes.LastIndexByte(part, '\n'); i >= 0 {
					boundary = start + int64(i) + 1
					break
				}
				end = start
			}
			if err := file.Truncate(boundary); err != nil {
				return err
			}
		}
	}
	if _, err := file.Write(records); err != nil {
		return err
	}
	start := time.Now()
	err = file.Sync()
	s.home.WriterPhases().JournalSync += time.Since(start)
	return err
}
