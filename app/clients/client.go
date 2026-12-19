package clients

import (
	"github.com/NNull13/GoWorkerAI/app/runtime"
)

type Interface interface {
	Subscribe(*runtime.Runtime)
}

type Client struct {
	runtime *runtime.Runtime
}
