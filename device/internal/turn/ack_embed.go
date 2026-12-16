package turn

import _ "embed"

//go:embed ackclip/task.pcm
var defaultTaskPCM []byte

//go:embed ackclip/lookup.pcm
var defaultLookupPCM []byte

//go:embed ackclip/greet.pcm
var defaultGreetPCM []byte
