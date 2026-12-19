package diagnostics

import (
	"log"
)

// ServerErrorLog is for http.Server.ErrorLog. net/http writes free text there,
// including panic values, stacks, and peer addresses, so every byte is
// discarded and one fixed event is written per message.
func (l *Logger) ServerErrorLog() *log.Logger {
	return log.New(serverErrorSink{logger: l}, "", 0)
}

type serverErrorSink struct{ logger *Logger }

func (s serverErrorSink) Write(message []byte) (int, error) {
	s.logger.HTTPServerError(ReasonInternalError)
	return len(message), nil
}
