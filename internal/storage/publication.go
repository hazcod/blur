package storage

// ReadPublicationFence guards a tiny installation of already-loaded results.
// Tokens belong to this open store instance. Methods never wait for a writer;
// callbacks must not access storage or call back into Client.
type ReadPublicationFence interface {
	BeginPublicationRead() (uint64, bool)
	PublishRead(epoch uint64, publish func()) bool
}

// VoiceReadPublicationFence binds the authenticated meeting archive, allowing
// unrelated foreground captures to continue during voice generation/readback.
// Voice additions, metadata changes, erasure and store closure invalidate it.
type VoiceReadPublicationFence interface {
	BeginVoicePublicationRead() (uint64, bool)
	PublishVoiceRead(epoch uint64, publish func()) bool
}

// TopicReadPublicationFence invalidates correction-sensitive topic reads for
// authority changes while allowing independent new observations to arrive.
type TopicReadPublicationFence interface {
	BeginTopicPublicationRead() (uint64, bool)
	PublishTopicRead(epoch uint64, publish func()) bool
}

// AnswerReadPublicationFence binds everything one answer may cite: screen
// sources, corrections, committed activity and the recording archive. It
// tolerates only the appends TopicReadPublicationFence tolerates, and none of
// those when they touch the recording archive, so a screen capture that
// arrives while an answer is being prepared does not reject it. Erasure, every
// other committed change and store closure do.
type AnswerReadPublicationFence interface {
	BeginAnswerPublicationRead() (uint64, bool)
	PublishAnswerRead(epoch uint64, publish func()) bool
}
