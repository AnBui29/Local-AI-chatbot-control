package media

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// VideoOptions controls the optional ffmpeg transcode. WhatsApp/Zalo/Messenger
// all accept MP4/H.264; the long edge is capped and the bitrate is reduced only
// when the first pass is still above MaxBytes.
type VideoOptions struct {
	MaxEdge   int
	MaxBytes  int64
	CRF       int
	Preset    string
	AudioRate string
	Timeout   time.Duration
}

// DefaultVideoOptions matches the media design: 1280 long edge, 8 MB target.
func DefaultVideoOptions() VideoOptions {
	return VideoOptions{MaxEdge: 1280, MaxBytes: 8 << 20, CRF: 26,
		Preset: "veryfast", AudioRate: "96k", Timeout: 3 * time.Minute}
}

// ErrFFmpegUnavailable means the host has no ffmpeg; callers should store the
// original video (pass-through) instead of failing the upload.
var ErrFFmpegUnavailable = errors.New("media: ffmpeg is not installed")

// StoreRawMaxBytes is the largest passthrough attachment accepted by StoreRaw.
const StoreRawMaxBytes int64 = 64 << 20

// FFmpegPath returns the configured or bundled ffmpeg binary, or "".
func FFmpegPath(botRoot string) string {
	if value := strings.TrimSpace(os.Getenv("FFMPEG_PATH")); value != "" {
		if _, err := os.Stat(value); err == nil {
			return value
		}
	}
	for _, candidate := range []string{
		filepath.Join(botRoot, "tools", "ffmpeg", "ffmpeg.exe"),
		filepath.Join(botRoot, "tools", "ffmpeg", "ffmpeg"),
	} {
		if _, err := os.Stat(candidate); err == nil {
			return candidate
		}
	}
	if path, err := exec.LookPath("ffmpeg"); err == nil {
		return path
	}
	return ""
}

// TranscodeVideo converts raw video bytes to H.264/AAC MP4 with faststart and
// stores the result as a passthrough media asset. It retries at a lower bitrate
// when the first pass exceeds MaxBytes.
func TranscodeVideo(botRoot string, raw []byte, mimeType string) (Stored, error) {
	binary := FFmpegPath(botRoot)
	if binary == "" {
		return Stored{}, ErrFFmpegUnavailable
	}
	options := DefaultVideoOptions()
	tempDir, err := os.MkdirTemp("", "cp-video-*")
	if err != nil {
		return Stored{}, err
	}
	defer os.RemoveAll(tempDir)
	input := filepath.Join(tempDir, "input"+videoExtension(mimeType))
	if err := os.WriteFile(input, raw, 0o600); err != nil {
		return Stored{}, err
	}
	passes := []int{options.CRF, 30, 34}
	for index, crf := range passes {
		output := filepath.Join(tempDir, fmt.Sprintf("output-%d.mp4", index))
		if err := runFFmpeg(binary, input, output, options, crf); err != nil {
			return Stored{}, err
		}
		encoded, err := os.ReadFile(output)
		if err != nil {
			return Stored{}, err
		}
		if len(encoded) == 0 {
			return Stored{}, errors.New("media: ffmpeg produced an empty video")
		}
		if int64(len(encoded)) <= options.MaxBytes || index == len(passes)-1 {
			if int64(len(encoded)) > StoreRawMaxBytes {
				return Stored{}, ErrTooLarge
			}
			return StoreRaw(botRoot, encoded, "video/mp4")
		}
	}
	return Stored{}, ErrTooLarge
}

func runFFmpeg(binary, input, output string, options VideoOptions, crf int) error {
	ctx, cancel := context.WithTimeout(context.Background(), options.Timeout)
	defer cancel()
	edge := options.MaxEdge
	if edge <= 0 {
		edge = 1280
	}
	filter := fmt.Sprintf("scale=w='min(%d,iw)':h='min(%d,ih)':force_original_aspect_ratio=decrease", edge, edge)
	args := []string{
		"-hide_banner", "-loglevel", "error", "-y", "-i", input,
		"-vf", filter, "-c:v", "libx264", "-preset", options.Preset,
		"-crf", fmt.Sprintf("%d", crf), "-pix_fmt", "yuv420p",
		"-c:a", "aac", "-b:a", options.AudioRate,
		"-movflags", "+faststart", output,
	}
	command := exec.CommandContext(ctx, binary, args...)
	var stderr bytes.Buffer
	command.Stderr = &stderr
	if err := command.Run(); err != nil {
		if ctx.Err() != nil {
			return fmt.Errorf("media: ffmpeg timed out: %w", ctx.Err())
		}
		message := strings.TrimSpace(stderr.String())
		if len(message) > 400 {
			message = message[:400]
		}
		return fmt.Errorf("media: ffmpeg failed: %s: %w", message, err)
	}
	return nil
}

func videoExtension(mimeType string) string {
	switch strings.ToLower(strings.TrimSpace(strings.SplitN(mimeType, ";", 2)[0])) {
	case "video/quicktime":
		return ".mov"
	case "video/webm":
		return ".webm"
	case "video/x-matroska":
		return ".mkv"
	default:
		return ".mp4"
	}
}
