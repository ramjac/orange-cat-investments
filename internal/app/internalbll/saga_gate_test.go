package internalbll

import (
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestBeginEmployeeSaga_SerializesPerEmployee(t *testing.T) {
	s := &Server{}

	release, started := s.beginEmployeeSaga("emp-1")
	assert.True(t, started)

	_, busy := s.beginEmployeeSaga("emp-1")
	assert.False(t, busy)

	releaseOther, startedOther := s.beginEmployeeSaga("emp-2")
	assert.True(t, startedOther)
	releaseOther()

	release()
	releaseAgain, startedAgain := s.beginEmployeeSaga("emp-1")
	assert.True(t, startedAgain)
	releaseAgain()
}

func TestBeginEmployeeSaga_MutualExclusionUnderConcurrency(t *testing.T) {
	s := &Server{}
	const workers = 32
	var (
		mu            sync.Mutex
		current       int
		maxConcurrent int
	)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			release, started := s.beginEmployeeSaga("emp-shared")
			if !started {
				return
			}
			mu.Lock()
			current++
			if current > maxConcurrent {
				maxConcurrent = current
			}
			mu.Unlock()
			release()
			mu.Lock()
			current--
			mu.Unlock()
		}()
	}
	wg.Wait()
	assert.Equal(t, 1, maxConcurrent)
}
