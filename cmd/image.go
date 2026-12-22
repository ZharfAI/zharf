package cmd

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const imageUsage = `Usage: zharf image "what to show" [-o file] [flags]
       zharf image "what to change" --edit photo.jpg [-o file]

Makes a picture from words, or edits one, and saves it. The file's path goes to stdout, so
scripts and coding agents can use it. Each picture is paid from your wallet, never your plan;
its cost is shown when it is done.

  zharf image "یک گربه‌ی نارنجی کنار پنجره" -o cat.png
  zharf image "A poster for a jazz night" --aspect 3:4 -n 2
  zharf image "Make the sky a sunset" --edit street.jpg

Flags:
  -o, --output FILE   Where to save it (default zharf-image-<time> in this folder). With -n,
                      the files are numbered
  -e, --edit PHOTO    A picture to edit; give it up to 4 times to combine pictures
  -m, --model ID      An image model (default: a good, inexpensive one;
                      see 'zharf models --type image')
      --aspect W:H    The shape, such as 16:9 or 3:4
  -n, --count N       How many (1 to 4). Each one is charged
      --force         Write over a file that is already there
      --job ID        Fetch a picture that was still being made when zharf stopped waiting`

var imageFlags = []flagDef{
	{long: "output", short: "o", value: true}, {long: "edit", short: "e", value: true, many: true},
	{long: "model", short: "m", value: true}, {long: "aspect", value: true}, {long: "count", short: "n", value: true},
	{long: "force"}, {long: "job", value: true},
}

// ── The platform's tools: its MCP server, POST /mcp ─────────────────────────────────────────

const (
	mcpProtocol = "2025-06-18"
	// The platform answers within about 45 seconds; the rest is a slow line carrying pictures.
	toolCallTimeout = 4 * time.Minute
	toolCheckEvery  = 5 * time.Second
	toolWait        = 10 * time.Minute
	largestPhoto    = 10 << 20
	largestResult   = 100 << 20
)

type toolResult struct {
	JobID        string          `json:"job_id"`
	Status       string          `json:"status"`
	FilesPending bool            `json:"files_pending"`
	Error        json.RawMessage `json:"error"`
	Images       []toolFile      `json:"images"`
	Files        []toolFile      `json:"files"`
	CostZharf    zharfAmount     `json:"cost_zharf"`
}

type toolFile struct {
	URL string `json:"url"`
}

// running says whether the answer is a job that has not ended.
func (r *toolResult) running() bool {
	if r.JobID == "" || r.Status == "" {
		return false
	}
	if r.FilesPending {
		return true
	}
	switch strings.ToLower(r.Status) {
	case "succeeded", "completed", "done", "failed", "cancelled", "canceled", "expired":
		return false
	}
	return true
}

func (r *toolResult) failure() string {
	switch strings.ToLower(r.Status) {
	case "failed", "cancelled", "canceled", "expired":
	default:
		return ""
	}
	var text string
	var detail struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(r.Error, &text) == nil && text != "" {
		return text
	}
	if json.Unmarshal(r.Error, &detail) == nil && detail.Message != "" {
		return detail.Message
	}
	return "it ended without a picture (" + r.Status + ")"
}

// callTool makes one call, once: most are charged, and one whose answer was lost may have arrived.
func (c *Client) callTool(ctx context.Context, name string, args map[string]any) (*toolResult, error) {
	ctx, cancel := context.WithTimeout(ctx, toolCallTimeout)
	defer cancel()
	resp, err := c.do(ctx, http.MethodPost, "/mcp", map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": name, "arguments": args},
	}, true, http.Header{"Mcp-Protocol-Version": {mcpProtocol}})
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var answer struct {
		Result *struct {
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
			Structured json.RawMessage `json:"structuredContent"`
			IsError    bool            `json:"isError"`
		} `json:"result"`
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&answer); err != nil {
		return nil, fmt.Errorf("unexpected answer from %s/mcp: %w", c.BaseURL, err)
	}
	if answer.Error != nil {
		return nil, errors.New(answer.Error.Message)
	}
	if answer.Result == nil {
		return nil, fmt.Errorf("unexpected answer from %s/mcp", c.BaseURL)
	}
	if answer.Result.IsError {
		var said []string
		for _, part := range answer.Result.Content {
			if part.Type == "text" && part.Text != "" {
				said = append(said, part.Text)
			}
		}
		if len(said) == 0 {
			said = []string{"the platform refused this"}
		}
		return nil, errors.New(strings.Join(said, "\n"))
	}
	var out toolResult
	if len(answer.Result.Structured) > 0 {
		if err := json.Unmarshal(answer.Result.Structured, &out); err != nil {
			return nil, fmt.Errorf("unexpected answer from %s/mcp: %w", c.BaseURL, err)
		}
	}
	return &out, nil
}

// ── The command ─────────────────────────────────────────────────────────────────────────────

var pictureKinds = map[string]string{"image/png": ".png", "image/jpeg": ".jpg", "image/webp": ".webp", "image/gif": ".gif"}

func photoArgument(path string) (map[string]any, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if info.IsDir() || info.Size() == 0 || info.Size() > largestPhoto {
		return nil, usageErr("%s must be a picture of at most 10 MB", path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	kind := http.DetectContentType(data)
	if kind != "image/png" && kind != "image/jpeg" && kind != "image/webp" {
		return nil, usageErr("%s is not a PNG, JPEG or WebP picture", path)
	}
	return map[string]any{
		"download_url": "data:" + kind + ";base64," + base64.StdEncoding.EncodeToString(data),
		"file_id":      filepath.Base(path), "mime_type": kind,
	}, nil
}

// numbered is the i-th of n files: cat.png, or cat-1.png, cat-2.png.
func numbered(path string, i, n int) string {
	if n == 1 {
		return path
	}
	ext := filepath.Ext(path)
	return strings.TrimSuffix(path, ext) + "-" + strconv.Itoa(i+1) + ext
}

func cmdImage(a *app, p parsed) error {
	job := p.str("job", "")
	prompt := strings.TrimSpace(strings.Join(p.args, " "))
	if prompt == "" && job == "" {
		return usageErr("what should it show? e.g. zharf image \"a cat by the window\" -o cat.png")
	}
	count := 1
	if n, err := p.integer("count"); err != nil {
		return usageErr("%v", err)
	} else if n != nil {
		count = *n
	}
	if count < 1 || count > 4 {
		return usageErr("--count is 1 to 4")
	}

	// Everything that can be refused is refused before the call that is charged.
	output := p.str("output", "")
	if output != "" {
		if info, err := os.Stat(output); err == nil && info.IsDir() {
			output = filepath.Join(output, "zharf-image-"+time.Now().Format("20060102-150405"))
		} else if folder, err := os.Stat(filepath.Dir(output)); err != nil || !folder.IsDir() {
			return usageErr("there is no folder %s", filepath.Dir(output))
		}
	} else {
		output = "zharf-image-" + time.Now().Format("20060102-150405")
	}
	if !p.has("force") {
		for i := 0; i < count; i++ {
			if path := numbered(output, i, count); fileExists(path) {
				return usageErr("%s is already there; choose another name, or add --force", path)
			}
		}
	}
	args := map[string]any{"prompt": prompt, "n": count}
	tool := "generate_image"
	if photos := p.list("edit"); len(photos) > 0 {
		if len(photos) > 4 {
			return usageErr("--edit takes at most 4 pictures")
		}
		tool = "edit_image"
		images := make([]any, 0, len(photos))
		for _, path := range photos {
			image, err := photoArgument(path)
			if err != nil {
				return err
			}
			images = append(images, image)
		}
		args["images"] = images
	}
	if model := strings.TrimSuffix(p.str("model", ""), ":latest"); model != "" {
		args["model"] = model
	}
	if aspect := p.str("aspect", ""); aspect != "" {
		args["aspect_ratio"] = aspect
	}

	c, _, err := a.client(true)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	result := &toolResult{JobID: job, Status: "running"}
	if job == "" {
		fmt.Fprintln(a.stderr, a.errp.dim("Making the picture… (often 10 to 60 seconds)"))
		if result, err = c.callTool(ctx, tool, args); err != nil {
			var netErr *NetworkError
			if errors.As(err, &netErr) || ctx.Err() != nil || errors.Is(err, context.DeadlineExceeded) {
				fmt.Fprintf(a.stderr, "The answer did not arrive. The picture may still have been made and charged: look at %s/gallery before asking again.\n", a.baseURL)
			}
			return err
		}
	}
	if result, err = a.awaitTool(ctx, c, result); err != nil {
		return err
	}
	files := result.Images
	if len(files) == 0 {
		files = result.Files
	}
	if len(files) == 0 {
		return errors.New("the platform's answer had no picture in it")
	}
	for i, file := range files {
		path, err := a.savePicture(ctx, file.URL, numbered(output, i, len(files)), p.has("force"))
		if err != nil {
			return fmt.Errorf("%w\nIt was made and charged. Fetch it within the hour: %s", err, file.URL)
		}
		fmt.Fprintln(a.stdout, path)
	}
	if result.CostZharf != "" {
		fmt.Fprintln(a.stderr, a.errp.dim(result.CostZharf.String()+" ژرف from your wallet"))
	} else {
		// Not settled yet when the answer came.
		fmt.Fprintln(a.stderr, a.errp.dim("Paid from your wallet; the cost shows on the site in a few seconds."))
	}
	return nil
}

func fileExists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// awaitTool asks about a job until it ends. Asking is free, so a lost connection is asked again.
func (a *app) awaitTool(ctx context.Context, c *Client, result *toolResult) (*toolResult, error) {
	id, deadline := result.JobID, time.Now().Add(toolWait)
	later := fmt.Sprintf("It is still being made. Fetch it later with: zharf image --job %s", id)
	for result.running() {
		if time.Now().After(deadline) {
			return nil, errors.New(later)
		}
		if a.sleep(ctx, toolCheckEvery) != nil {
			fmt.Fprintln(a.stderr, "\n"+later)
			return nil, errCancelled
		}
		next, err := c.callTool(ctx, "check_job", map[string]any{"job_id": id})
		if err != nil {
			var netErr *NetworkError
			var apiErr *APIError
			if errors.As(err, &netErr) || (errors.As(err, &apiErr) && (apiErr.Status >= 500 || apiErr.Status == http.StatusTooManyRequests)) {
				continue
			}
			return nil, err
		}
		if next.JobID == "" {
			next.JobID = id
		}
		result = next
	}
	if said := result.failure(); said != "" {
		return nil, errors.New(said)
	}
	return result, nil
}

// savePicture fetches a finished picture. Its link lasts an hour and needs no key, so none is sent.
func (a *app) savePicture(ctx context.Context, link, path string, overwrite bool) (string, error) {
	var data []byte
	var kind string
	var err error
	for try := 0; try < 3; try++ {
		if data, kind, err = a.fetchPicture(ctx, link); err == nil {
			break
		}
		if a.sleep(ctx, time.Second) != nil {
			return "", ctx.Err()
		}
	}
	if err != nil {
		return "", err
	}
	switch ext := strings.ToLower(filepath.Ext(path)); {
	case ext == "":
		path += pictureKinds[kind]
	case pictureKinds[kind] != "" && ext != pictureKinds[kind] && !(ext == ".jpeg" && kind == "image/jpeg"):
		fmt.Fprintln(a.stderr, a.errp.dim(fmt.Sprintf("Note: %s holds a %s picture.", filepath.Base(path), strings.ToUpper(pictureKinds[kind][1:]))))
	}
	mode := os.O_CREATE | os.O_WRONLY | os.O_EXCL
	if overwrite {
		mode = os.O_CREATE | os.O_WRONLY | os.O_TRUNC
	}
	f, err := os.OpenFile(path, mode, 0o644)
	if err != nil {
		return "", err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return "", err
	}
	return path, f.Close()
}

func (a *app) fetchPicture(ctx context.Context, link string) ([]byte, string, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, link, nil)
	if err != nil {
		return nil, "", errors.New("the platform's answer had no usable link")
	}
	req.Header.Set("User-Agent", userAgent())
	resp, err := a.httpc.Do(req)
	if err != nil {
		return nil, "", unwrapURLError(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("the picture could not be fetched (HTTP %d)", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, largestResult+1))
	if err != nil {
		return nil, "", err
	}
	if len(data) == 0 || len(data) > largestResult {
		return nil, "", errors.New("the picture could not be fetched whole")
	}
	return data, http.DetectContentType(data), nil
}
