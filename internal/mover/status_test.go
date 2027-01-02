package mover

import "testing"

// A run that ends between the two looks of Status must not be shown as ended
// with the numbers it had while it was running.
func TestStatusOfARunThatEndsMeanwhile(t *testing.T) {
	rt := Runtime(t.TempDir())
	rt.write(Status{Summary: Summary{Moved: 1}})
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
			}
			release, err := rt.Lock()
			if err != nil {
				continue
			}
			rt.write(Status{Running: true})
			rt.write(Status{Summary: Summary{Moved: 1}})
			release()
		}
	}()
	for range 20000 {
		if s, err := rt.Status(); err != nil || !s.Running && s.Summary.Moved != 1 {
			t.Errorf("ended, but with the numbers of the run: %+v, %v", s, err)
			break
		}
	}
	close(stop)
	<-done
}
