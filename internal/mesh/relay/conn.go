package relay

import (
	"bufio"
	"net"
	"time"
)

// pump moves frames over one connection until it fails or stop is closed.
// Queued packets are written together, and keepalives show the other side the
// connection is alive. received is called for every packet read.
func pump(conn net.Conn, r *bufio.Reader, queue <-chan Packet, stop <-chan struct{}, received func(Packet)) error {
	done := make(chan struct{})
	writeError := make(chan error, 1)
	go func() {
		err := write(conn, queue, stop, done)
		conn.Close() // ends the read below
		writeError <- err
	}()

	var readError error
	for {
		if readError = conn.SetReadDeadline(time.Now().Add(readTimeout)); readError != nil {
			break
		}
		p, err := readFrame(r)
		if err != nil {
			readError = err
			break
		}
		if len(p.Data) > 0 {
			received(p)
		}
	}
	close(done)
	conn.Close()
	if err := <-writeError; err != nil {
		return err
	}
	return readError
}

func write(conn net.Conn, queue <-chan Packet, stop, done <-chan struct{}) error {
	w := bufio.NewWriterSize(conn, 16<<10)
	tick := time.NewTicker(keepaliveEvery)
	defer tick.Stop()
	for {
		var p Packet
		select {
		case p = <-queue:
		case <-tick.C:
			p = Packet{}
		case <-stop:
			return nil
		case <-done:
			return nil
		}
		if err := conn.SetWriteDeadline(time.Now().Add(writeTimeout)); err != nil {
			return err
		}
		if err := writeFrame(w, p); err != nil {
			return err
		}
		for more := len(queue); more > 0; more-- {
			if err := writeFrame(w, <-queue); err != nil {
				return err
			}
		}
		if err := w.Flush(); err != nil {
			return err
		}
	}
}
