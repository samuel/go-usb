package usb

import (
	"sync"
	"unsafe"
)

// BufferPool is a free list of fixed-size byte buffers for reusing transfer
// buffers in hot submit and complete loops. It is safe for concurrent use. Get
// and Put do not allocate once the pool is warm. The zero value is not usable;
// construct one with NewBufferPool.
type BufferPool struct {
	size int
	// pool holds a pointer to each free buffer's first byte. A pointer fits in
	// an interface without boxing, where a []byte or a fresh *[]byte would
	// allocate on every Put. Every pooled buffer has capacity size, so Get
	// rebuilds the slice from the pointer alone.
	pool sync.Pool
}

// NewBufferPool returns a pool that hands out buffers of exactly size bytes. It
// panics if size is not positive.
func NewBufferPool(size int) *BufferPool {
	if size <= 0 {
		panic("usb: BufferPool size must be positive")
	}
	bp := &BufferPool{size: size}
	bp.pool.New = func() any {
		return unsafe.SliceData(make([]byte, size))
	}
	return bp
}

// Size is the length of buffers this pool produces.
func (bp *BufferPool) Size() int { return bp.size }

// Get returns a buffer of the pool's size. Its contents are unspecified and may
// hold data from a previous use.
func (bp *BufferPool) Get() []byte {
	return unsafe.Slice(bp.pool.Get().(*byte), bp.size)
}

// Put returns a buffer to the pool for reuse. A buffer whose capacity differs
// from the pool's size is dropped rather than pooled. Do not use the buffer
// after returning it.
func (bp *BufferPool) Put(b []byte) {
	if cap(b) != bp.size {
		return
	}
	bp.pool.Put(unsafe.SliceData(b))
}
