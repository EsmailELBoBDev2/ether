package overlays

import (
	"bytes"
	"context"
	"crypto/sha256"
	"image"
	"time"

	"github.com/braedonsaunders/ether/internal/frontend/kit/images"
	"github.com/braedonsaunders/ether/internal/lru"
)

type decodedPoster struct {
	image   image.Image
	size    int64
	expires time.Time
}

func newDecodedCache(limit int64) *lru.Cache[[32]byte, decodedPoster] {
	return lru.New(lru.Options[[32]byte, decodedPoster]{
		MaxCost: limit,
		Cost:    func(_ [32]byte, value decodedPoster) int64 { return value.size },
	})
}

// decodeSource shares recently decoded artwork across design and size changes.
// Only immutable JPEG bases are retained. Other formats use their ordinary
// decoder and never occupy the decoded-image budget.
func (c *posterCache) decodeSource(ctx context.Context, data []byte) (image.Image, error) {
	decode := func() (image.Image, error) {
		img, _, err := image.Decode(bytes.NewReader(data))
		return img, err
	}
	if c.decodedLimit <= 0 || images.NoStore(ctx) || len(data) < 2 || data[0] != 0xff || data[1] != 0xd8 {
		return decode()
	}
	key := sha256.Sum256(data)
	value, err, _ := c.decoding.Do(string(key[:]), func() (any, error) {
		c.mu.Lock()
		now := time.Now()
		if cached, ok := c.decoded.Get(key); ok && now.Before(cached.expires) {
			c.mu.Unlock()
			return cached.image, nil
		}
		c.mu.Unlock()
		img, err := decode()
		if err != nil {
			return nil, err
		}
		if ycbcr, ok := img.(*image.YCbCr); ok {
			size := int64(len(ycbcr.Y) + len(ycbcr.Cb) + len(ycbcr.Cr))
			if size <= c.decodedLimit {
				c.mu.Lock()
				c.decoded.RemoveFunc(func(_ [32]byte, value decodedPoster) bool {
					return !now.Before(value.expires)
				})
				c.decoded.Add(key, decodedPoster{image: img, size: size, expires: now.Add(20 * time.Second)})
				c.mu.Unlock()
			}
		}
		return img, nil
	})
	if err != nil {
		return nil, err
	}
	return value.(image.Image), nil
}
