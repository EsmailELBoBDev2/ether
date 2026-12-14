package blobcache

import (
	"errors"
	"os"
)

// ExternalStage reserves space for an external writer, including any scratch
// space it needs. The writer must stop before writing more than maxBytes and
// close its handles before returning. The caller still owns the partial.
func (p *Partial) ExternalStage(maxBytes, scratchBytes int64, write func(string) error) error {
	if p.size != 0 || maxBytes <= 0 || scratchBytes < 0 || maxBytes+scratchBytes < maxBytes {
		return errors.New("blobcache: invalid external stage")
	}
	if err := p.Reserve(maxBytes + scratchBytes); err != nil {
		return err
	}
	if p.f != nil {
		err := p.f.Close()
		p.f = nil
		if err != nil {
			return err
		}
	}
	path := p.n.partialDataPath(p.id)
	if err := write(path); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	p.f = f
	st, err := f.Stat()
	if err != nil {
		return err
	}
	if st.Size() <= 0 || st.Size() > maxBytes {
		return ErrTooLarge
	}
	p.accountWrite(int(st.Size()), st.Size())
	return nil
}

// Writable reports whether this cache can admit media files. Allocation still
// checks current budget, permissions and the volume guard.
func (c *Cache) Writable() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return !c.closed && !c.options.Disabled
}
