package payments

import (
	"sync"
	"time"
)

func fire() {
	go func() {}()
	time.AfterFunc(time.Second, func() {})
}

func fanOut() {
	var wg sync.WaitGroup
	wg.Go(func() {})
	wg.Wait()
}
