package ai

import "context"

// LocalClient adapts *Brain to the interfaces aiworker expects: the ReplyClient
// pair (GenerateReply + Summary) and the optional SuggestionClient
// (SuggestReplies). It is the drop-in replacement for the HTTP ai.Client on the
// reply path, wired behind a runtime switch so the Python service stays the
// default until the remaining endpoints are ported.
type LocalClient struct {
	Brain *Brain
}

func NewLocalClient(brain *Brain) *LocalClient { return &LocalClient{Brain: brain} }

func (c *LocalClient) GenerateReply(ctx context.Context, botID, conversationID, messageID string) (*ReplyResult, error) {
	return c.Brain.GenerateReply(ctx, botID, conversationID, messageID)
}

func (c *LocalClient) GenerateReplyWithSecrets(ctx context.Context, botID, conversationID, messageID string,
	pluginSecrets map[string]string) (*ReplyResult, error) {
	return c.Brain.GenerateReplyWithSecrets(ctx, botID, conversationID, messageID, pluginSecrets)
}

func (c *LocalClient) Summary(ctx context.Context, botID, conversationID string, maxChars int) (map[string]any, error) {
	return c.Brain.Summary(ctx, botID, conversationID, maxChars)
}

func (c *LocalClient) SuggestReplies(ctx context.Context, botID, conversationID string, count int) (map[string]any, error) {
	return c.Brain.Suggestions(ctx, botID, conversationID, count)
}
