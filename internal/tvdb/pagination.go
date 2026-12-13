package tvdb

type pageProgress struct {
	total    int
	expected bool
}

// advance checks progress against the provider's links and cumulative total.
// A full unmarked page may warrant a probe when the page size is known.
func (p *pageProgress) advance(links pageLinks, size, before, read, pageSize int) (bool, error) {
	if links.Total != nil {
		p.total = max(p.total, *links.Total)
	}
	more := links.Next != "" || p.total > read
	if read == before && (size > 0 || p.expected || more) {
		return false, ErrInvalidResponse
	}
	p.expected = more
	return more || (links.Total == nil && pageSize > 0 && size >= pageSize), nil
}
