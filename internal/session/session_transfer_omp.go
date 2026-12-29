package session

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
)

func inspectOMPTransferTranscript(path string) error {
	file, err := os.Open(path) // #nosec G304 -- scoped Oh My Pi transcript
	if err != nil {
		return err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("refusing non-regular Oh My Pi transcript")
	}
	if info.Size() > maxTransferArtifactBytes {
		return fmt.Errorf("Oh My Pi transcript exceeds %d bytes", maxTransferArtifactBytes)
	}
	return validateOMPTransferTranscript(file)
}

// Oh My Pi's image blobs are stored outside the instance's transcript
// directory. Refuse those transcripts until the transfer can carry the
// referenced content; otherwise --continue silently loses the images.
func validateOMPTransferTranscript(r io.Reader) error {
	limited := &io.LimitedReader{R: r, N: maxTransferArtifactBytes + 1}
	reader := bufio.NewReader(limited)
	for {
		line, err := reader.ReadBytes('\n')
		if limited.N == 0 {
			return fmt.Errorf("Oh My Pi transcript exceeds %d bytes", maxTransferArtifactBytes)
		}
		var value any
		// Oh My Pi skips malformed lines and may have a title slot before
		// the header. Decode valid entries, including escaped JSON strings.
		if json.Unmarshal(line, &value) == nil && ompTransferHasBlobRef(value, "") {
			return fmt.Errorf("Oh My Pi transcript refers to external image data that cannot be moved")
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

func ompTransferHasBlobRef(value any, key string) bool {
	isRef := func(value any) bool {
		text, _ := value.(string)
		return strings.HasPrefix(text, "blob:sha256:")
	}
	switch value := value.(type) {
	case []any:
		for _, item := range value {
			if ompTransferHasBlobRef(item, key) {
				return true
			}
		}
	case map[string]any:
		kind, _ := value["type"].(string)
		mimeType, _ := value["mimeType"].(string)
		if isRef(value["image_url"]) || (kind == "image_generation_call" && isRef(value["result"])) ||
			(isRef(value["data"]) && ((key == "content" && kind == "image") ||
				(key == "images" && (kind == "image" || strings.HasPrefix(strings.ToLower(mimeType), "image/"))))) {
			return true
		}
		for childKey, child := range value {
			if ompTransferHasBlobRef(child, childKey) {
				return true
			}
		}
	}
	return false
}
