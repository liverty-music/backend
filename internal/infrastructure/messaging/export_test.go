package messaging

// NewConsumerHealthWithClock exposes newConsumerHealth for testing with a fake
// clock.
var NewConsumerHealthWithClock = newConsumerHealth

// ConnectWithRetry exposes connectWithRetry for testing with a short budget.
var ConnectWithRetry = connectWithRetry

// NATSReconnectDelay exposes natsReconnectDelay for testing.
var NATSReconnectDelay = natsReconnectDelay

// WarnOnDisconnect exposes warnOnDisconnect for testing.
var WarnOnDisconnect = warnOnDisconnect

// SubjectMatches exposes subjectMatches for testing.
var SubjectMatches = subjectMatches

// NewForwarderWithAckDeadline is NewForwarder with a deadline of the test's.
var NewForwarderWithAckDeadline = newForwarder
