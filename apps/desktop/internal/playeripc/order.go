package playeripc

import "github.com/SyngUp/amcore-hiro-go/queue"

// Repeat modes shared by native player-addon and browser Wasm playback.
const (
	RepeatOff = queue.RepeatOff
	RepeatOne = queue.RepeatOne
	RepeatAll = queue.RepeatAll
)

// QueueOrder keeps IPC and browser callers on the SDK's occurrence order.
type QueueOrder = queue.Order
