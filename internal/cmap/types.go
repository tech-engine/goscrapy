package cmap

type opts struct {
	size int
}

type Void[V any] struct {
	Data V
}
