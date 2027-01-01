package di

import "time"

// servesNoCalls is the call timeout of the use cases in a process that answers
// no calls (the workflow worker and the jobs). Nothing there calls what has one.
const servesNoCalls time.Duration = 0
