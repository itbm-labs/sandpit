package audit

// This file holds the stubs of the implementation. Replace each stub.

type log struct{}

func open(Options) (*Log, error)             { panic("unimplemented") }
func (l *log) write(Record)                  { panic("unimplemented") }
func (l *log) query(Query) ([]Record, error) { panic("unimplemented") }
func (l *log) close() error                  { panic("unimplemented") }
