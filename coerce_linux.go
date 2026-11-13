package usb

type coercableInts interface {
	~int | ~int8 | ~int16 | ~int32 | ~int64 | ~uint | ~uint8 | ~uint16 | ~uint32 | ~uint64
}

func coerceIntWithError[TO, TI coercableInts](v TI, err error) (TO, error) {
	return TO(v), err
}
