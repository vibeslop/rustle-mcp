package fetch

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/vibeslop/rustle-mcp/v2/internal/rustle"
)

// Remote is a file on a web server, read by byte range, so that one moment of a long video
// costs the bytes of that moment. What was read is kept for the calls that follow.
type Remote struct {
	url  string
	size int64

	mu     sync.Mutex
	blocks map[int64]*block
	// order is the blocks from the least recently used on.
	order []int64
	held  int64
	// all is the whole file, from a server that doesn't answer ranges.
	all []byte
}

type block struct {
	done chan struct{}
	data []byte
	err  error
}

const (
	blockSize = 256 << 10
	// atOnce is the most one request asks for; more is asked for side by side.
	atOnce = 4 << 20
	// keep is how many bytes stay in memory for each file.
	keep = 48 << 20
	// wholeLimit is the largest file read whole when its server knows no ranges.
	wholeLimit = 512 << 20
)

// Open asks for the beginning of a file and learns its size.
func Open(ctx context.Context, url string) (*Remote, error) {
	r := &Remote{url: url, blocks: map[int64]*block{}}
	resp, cancel, err := r.ask(ctx, 0, blockSize-1, 60*time.Second)
	if err != nil {
		return nil, err
	}
	defer cancel()
	defer resp.Body.Close()
	// A redirect's target answers the next requests without it.
	r.url = resp.Request.URL.String()
	if resp.StatusCode == http.StatusOK {
		data, err := readBody(resp.Body, min(resp.ContentLength, wholeLimit), wholeLimit)
		if err != nil {
			if err == errTooLarge {
				return nil, rustle.Fail("The media server sends only whole files, and this one is over 512 MB.", "DOWNLOAD_TOO_LARGE", "Pass a local copy of the file.")
			}
			return nil, networkError(ctx)
		}
		r.all, r.size = data, int64(len(data))
		return r, nil
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, blockSize))
	if err != nil {
		return nil, networkError(ctx)
	}
	_, total, _ := strings.Cut(resp.Header.Get("Content-Range"), "/")
	if r.size, err = strconv.ParseInt(total, 10, 64); err != nil {
		if int64(len(data)) == blockSize {
			return nil, rustle.Fail("The media server doesn't say how long the file is.", "UNSUPPORTED_MEDIA", "Pass a local copy of the file.")
		}
		r.size = int64(len(data))
	}
	b := &block{done: make(chan struct{}), data: data}
	close(b.done)
	r.blocks[0], r.order, r.held = b, []int64{0}, int64(len(data))
	return r, nil
}

func networkError(ctx context.Context) error {
	if ctx.Err() != nil {
		return rustle.Cancelled()
	}
	return rustle.NetworkError()
}

func (r *Remote) ask(ctx context.Context, from, to int64, timeout time.Duration) (*http.Response, context.CancelFunc, error) {
	var last error
	for range 2 {
		attempt, cancel := context.WithTimeout(ctx, timeout)
		req, err := http.NewRequestWithContext(attempt, http.MethodGet, r.url, nil)
		if err != nil {
			cancel()
			return nil, nil, rustle.Fail("That URL is malformed.", "INVALID_SOURCE", "")
		}
		req.Header.Set("User-Agent", BrowserUA)
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", from, to))
		resp, err := Client().Do(req)
		if err != nil {
			cancel()
			if last = err; ctx.Err() != nil {
				break
			}
			continue
		}
		switch resp.StatusCode {
		case http.StatusOK, http.StatusPartialContent:
			return resp, cancel, nil
		}
		resp.Body.Close()
		cancel()
		if resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusUnauthorized {
			return nil, nil, rustle.Fail(fmt.Sprintf("The media host refused access (HTTP %d).", resp.StatusCode), "ACCESS_DENIED", "Use a public source, a direct media URL or a local file.")
		}
		return nil, nil, rustle.HTTPError(resp.StatusCode, "the media host")
	}
	if last != nil && ctx.Err() == nil {
		return nil, nil, rustle.Fail("Could not reach the media host.", "NETWORK_UNAVAILABLE", "Check network access, wait briefly, then retry.").Retry(0)
	}
	return nil, nil, networkError(ctx)
}

func (r *Remote) Size() int64 { return r.size }

// ReadAt reads the blocks p covers that aren't held, those side by side in one request.
func (r *Remote) ReadAt(ctx context.Context, p []byte, offset int64) (int, error) {
	if offset < 0 || offset >= r.size {
		return 0, io.EOF
	}
	if r.all != nil {
		return ended(copy(p, r.all[offset:]), len(p))
	}
	end := min(r.size, offset+int64(len(p)))
	first, last := offset/blockSize, (end-1)/blockSize
	wanted := make([]*block, 0, last-first+1)
	r.mu.Lock()
	for i := first; i <= last; i++ {
		b := r.blocks[i]
		if b == nil {
			// This one and the missing ones after it, in one request.
			run := []*block{}
			for j := i; j <= last && r.blocks[j] == nil && len(run) < atOnce/blockSize; j++ {
				b := &block{done: make(chan struct{})}
				r.blocks[j] = b
				run = append(run, b)
			}
			go r.fetch(context.WithoutCancel(ctx), i, run)
			b = r.blocks[i]
		}
		wanted = append(wanted, b)
	}
	r.mu.Unlock()
	n := 0
	for k, b := range wanted {
		select {
		case <-b.done:
		case <-ctx.Done():
			return n, rustle.Cancelled()
		}
		if b.err != nil {
			return n, b.err
		}
		from := int64(0)
		if k == 0 {
			from = offset - first*blockSize
		}
		if from < int64(len(b.data)) {
			n += copy(p[n:], b.data[from:])
		}
	}
	r.touch(first, last)
	return ended(n, len(p))
}

func ended(n, want int) (int, error) {
	if n < want {
		return n, io.EOF
	}
	return n, nil
}

func (r *Remote) fetch(ctx context.Context, first int64, run []*block) {
	from := first * blockSize
	to := min(r.size, from+int64(len(run))*blockSize)
	// At 100 kB/s at least.
	data, err := func() ([]byte, error) {
		resp, cancel, err := r.ask(ctx, from, to-1, 15*time.Second+time.Duration((to-from)/100)*time.Millisecond)
		if err != nil {
			return nil, err
		}
		defer cancel()
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusPartialContent {
			return nil, rustle.NetworkError()
		}
		data := make([]byte, to-from)
		if _, err := io.ReadFull(resp.Body, data); err != nil {
			return nil, rustle.NetworkError()
		}
		return data, nil
	}()
	r.mu.Lock()
	defer r.mu.Unlock()
	for i, b := range run {
		if err != nil {
			b.err = err
			// The next read asks again.
			delete(r.blocks, first+int64(i))
		} else {
			// Its own copy, so that dropping one block frees it.
			b.data = append([]byte(nil), data[min(len(data), i*blockSize):min(len(data), (i+1)*blockSize)]...)
			r.held += int64(len(b.data))
			r.order = append(r.order, first+int64(i))
		}
		close(b.done)
	}
	for r.held > keep && len(r.order) > len(run) {
		if old := r.blocks[r.order[0]]; old != nil {
			r.held -= int64(len(old.data))
			delete(r.blocks, r.order[0])
		}
		r.order = r.order[1:]
	}
}

// touch marks blocks as used last.
func (r *Remote) touch(first, last int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	kept, used := make([]int64, 0, len(r.order)), []int64{}
	for _, i := range r.order {
		if i >= first && i <= last {
			used = append(used, i)
		} else {
			kept = append(kept, i)
		}
	}
	r.order = append(kept, used...)
}
