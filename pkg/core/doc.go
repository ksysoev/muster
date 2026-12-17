// Package core holds muster's decision logic: the state of a run, the events that change it, the commands it
// asks for and the ports through which the rest of the program reaches the outside world.
//
// Reduce is a pure function. Given the same state and event it always returns the same new state and commands:
// it does no I/O, reads no clock and uses no randomness. Time enters only as the timestamp of an event.
// Replaying an event log from the zero State therefore reproduces every decision of a run:
//
//	var s core.State
//	for _, e := range events {
//		s, cmds, err = core.Reduce(s, e)
//		// handle err, execute cmds
//	}
package core
