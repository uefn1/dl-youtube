package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
)

type videoEntry struct {
	ID    string `json:"id"`
	URL   string `json:"url"`
	Title string `json:"title"`
}

type playlistInfo struct {
	ID      string        `json:"id"`
	URL     string        `json:"webpage_url"`
	Title   string        `json:"title"`
	Entries []videoEntry  `json:"entries"`
}

func runJSON(url string) ([]videoEntry, error) {
	args := []string{
		"--impersonate", "chrome",
		"--extractor-args", "youtube:player_client=default,-tv,-web_embedded",
		"--remote-components", "ejs:github",
		"--proxy", "socks5://127.0.0.1:40000",
		"--flat-playlist", "--dump-single-json", "--yes-playlist",
		"--ignore-errors", url,
	}
	cmd := exec.Command("yt-dlp", args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("playlist extraction failed: %w: %s", err, strings.TrimSpace(stderr.String()))
	}

	var info playlistInfo
	if err := json.Unmarshal(out, &info); err != nil {
		return nil, fmt.Errorf("could not parse yt-dlp JSON: %w", err)
	}
	if len(info.Entries) > 0 {
		entries := make([]videoEntry, 0, len(info.Entries))
		for _, entry := range info.Entries {
			if entry.ID != "" || entry.URL != "" {
				entries = append(entries, entry)
			}
		}
		// Match yt-dlp --playlist-reverse: process the oldest/list-first entries first.
		for left, right := 0, len(entries)-1; left < right; left, right = left+1, right-1 {
			entries[left], entries[right] = entries[right], entries[left]
		}
		return entries, nil
	}
	if info.ID != "" {
		return []videoEntry{{ID: info.ID, URL: info.URL, Title: info.Title}}, nil
	}
	return nil, fmt.Errorf("no downloadable video entries found")
}

func videoURL(entry videoEntry) string {
	if strings.HasPrefix(entry.URL, "http://") || strings.HasPrefix(entry.URL, "https://") {
		return entry.URL
	}
	return "https://www.youtube.com/watch?v=" + entry.ID
}

func downloadAndUpload(index int, entry videoEntry, mode string) error {
	url := videoURL(entry)
	if url == "" {
		return fmt.Errorf("entry has no URL or video ID")
	}

	format := "bestvideo+bestaudio/best"
	extra := []string{"--merge-output-format", "mp4", "--remux-video", "mp4"}
	switch mode {
	case "video_audio":
	case "video_only":
		format = "bestvideo"
		extra = nil
	case "audio_only":
		format = "bestaudio"
		extra = []string{"--extract-audio", "--audio-format", "best"}
	default:
		return fmt.Errorf("unsupported download mode %q", mode)
	}

	output := fmt.Sprintf("%05d - %%(title).200B.%%(ext)s", index)
	args := []string{
		"--impersonate", "chrome",
		"--extractor-args", "youtube:player_client=default,-tv,-web_embedded",
		"--remote-components", "ejs:github",
		"--proxy", "socks5://127.0.0.1:40000",
		"--no-playlist", "--no-progress",
		"--format", format, "-o", output,
		"--print", "after_move:filepath",
	}
	args = append(args, extra...)
	args = append(args, url)

	var stderr bytes.Buffer
	cmd := exec.Command("yt-dlp", args...)
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("download failed: %w: %s", err, strings.TrimSpace(stderr.String()))
	}

	downloadedPath := ""
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		line = strings.TrimSpace(line)
		if line != "" {
			downloadedPath = line
		}
	}
	if downloadedPath == "" {
		return fmt.Errorf("yt-dlp completed but did not return the output file path")
	}
	if !filepath.IsAbs(downloadedPath) {
		downloadedPath = filepath.Clean(downloadedPath)
	}
	if _, err := os.Stat(downloadedPath); err != nil {
		return fmt.Errorf("downloaded file not found at %q: %w", downloadedPath, err)
	}

	fmt.Printf("[%05d] Download complete: %s\n", index, downloadedPath)
	upload := exec.Command("bash", ".github/scripts/upload_download.sh", downloadedPath)
	upload.Stdout = os.Stdout
	upload.Stderr = os.Stderr
	if err := upload.Run(); err != nil {
		return fmt.Errorf("upload failed for %s: %w", downloadedPath, err)
	}
	_ = os.Remove(downloadedPath)
	fmt.Printf("[%05d] Upload complete: %s\n", index, entry.Title)
	return nil
}

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "Usage: downloader <video-or-playlist-url> <download-mode>")
		os.Exit(2)
	}
	sourceURL, mode := os.Args[1], os.Args[2]

	workers := 10
	if raw := os.Getenv("DOWNLOAD_WORKERS"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 && n <= 20 {
			workers = n
		}
	}

	entries, err := runJSON(sourceURL)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Printf("Found %d video(s); downloading with %d workers.\n", len(entries), workers)

	jobs := make(chan struct {
		index int
		entry videoEntry
	})
	var wg sync.WaitGroup
	var failed int
	var failMu sync.Mutex

	for worker := 0; worker < workers; worker++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for job := range jobs {
				var err error
				for attempt := 1; attempt <= 3; attempt++ {
					err = downloadAndUpload(job.index, job.entry, mode)
					if err == nil {
						break
					}
					fmt.Fprintf(os.Stderr, "[%05d] Attempt %d/3 failed: %v\n", job.index, attempt, err)
				}
				if err != nil {
					failMu.Lock()
					failed++
					failMu.Unlock()
					fmt.Fprintf(os.Stderr, "[%05d] Giving up on %s: %v\n", job.index, job.entry.Title, err)
				}
			}
		}()
	}

	for i, entry := range entries {
		jobs <- struct {
			index int
			entry videoEntry
		}{index: i + 1, entry: entry}
	}
	close(jobs)
	wg.Wait()

	fmt.Printf("Finished. Total: %d, failed: %d\n", len(entries), failed)
	if failed > 0 {
		os.Exit(1)
	}
}
