package server

import (
	"bytes"
	"container/list"
	"context"
	"image"
	"io"
	"runtime"
	"strconv"
	"sync"

	"golang.org/x/sync/semaphore"
)

// Thumbnails for media grids (Files → Chat media). A grid of full-resolution
// images downloads every original; ?thumb=1 answers a small JPEG/PNG instead.
// Media objects are immutable under their ID, so a thumbnail never goes stale
// and is cached in memory per replica, bounded by total bytes.
const (
	mediaThumbMaxSide     = 384
	mediaThumbSourceLimit = 40 << 20 // larger originals are served as they are
	mediaThumbCacheBytes  = 64 << 20
	mediaThumbCacheMaxAge = 7 * 24 * 3600
	mediaThumbMaxPixels   = 100_000_000 // ~400 MB decoded; larger canvases are served as they are
)

// Decoding is CPU- and memory-heavy; at most this many run at once.
var mediaThumbSlots = semaphore.NewWeighted(int64(max(1, runtime.NumCPU()/2)))

type mediaThumb struct {
	key         string
	data        []byte
	contentType string
}

type mediaThumbCache struct {
	mu    sync.Mutex
	order *list.List
	items map[string]*list.Element
	bytes int
}

var mediaThumbs = &mediaThumbCache{order: list.New(), items: map[string]*list.Element{}}

func (c *mediaThumbCache) get(key string) (mediaThumb, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.items[key]; ok {
		c.order.MoveToFront(el)
		t, ok := el.Value.(mediaThumb)
		return t, ok
	}
	return mediaThumb{}, false
}

func (c *mediaThumbCache) put(t mediaThumb) {
	if len(t.data) > mediaThumbCacheBytes/8 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.items[t.key]; ok {
		return
	}
	c.items[t.key] = c.order.PushFront(t)
	c.bytes += len(t.data)
	for c.bytes > mediaThumbCacheBytes {
		el := c.order.Back()
		old, _ := el.Value.(mediaThumb)
		c.order.Remove(el)
		delete(c.items, old.key)
		c.bytes -= len(old.data)
	}
}

// mediaThumbnail returns a downscaled copy of an image read from r, or
// ok=false when the original should be served instead (not an image the
// standard library decodes, too large, or already small).
func mediaThumbnail(ctx context.Context, key, contentType string, size int64, r io.Reader) (mediaThumb, bool) {
	if t, ok := mediaThumbs.get(key); ok {
		return t, true
	}
	switch contentType {
	case "image/png", "image/jpeg", "image/gif", "image/webp":
	default:
		return mediaThumb{}, false
	}
	if size <= 0 || size > mediaThumbSourceLimit {
		return mediaThumb{}, false
	}
	if err := mediaThumbSlots.Acquire(ctx, 1); err != nil {
		return mediaThumb{}, false
	}
	defer mediaThumbSlots.Release(1)
	data, err := io.ReadAll(io.LimitReader(r, mediaThumbSourceLimit+1))
	if err != nil || len(data) > mediaThumbSourceLimit {
		return mediaThumb{}, false
	}
	// A small file can declare an enormous canvas; refuse to decode one.
	if cfg, _, err := image.DecodeConfig(bytes.NewReader(data)); err != nil || cfg.Width*cfg.Height > mediaThumbMaxPixels {
		return mediaThumb{}, false
	}
	out, outType := imageScaled(data, mediaThumbMaxSide)
	if len(out) >= len(data) {
		// Already small (or undecodable): the original is the thumbnail.
		out, outType = data, contentType
	}
	t := mediaThumb{key: key, data: out, contentType: outType}
	mediaThumbs.put(t)
	return t, true
}

func mediaThumbKey(id string) string { return id + "@" + strconv.Itoa(mediaThumbMaxSide) }
