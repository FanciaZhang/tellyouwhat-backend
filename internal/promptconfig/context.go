package promptconfig

import "context"

type contextKey struct{}

// WithRevision pins the trusted configuration for one execution and its retries.
func WithRevision(ctx context.Context, r Revision) context.Context {
	return context.WithValue(ctx, contextKey{}, clone(r))
}
func FromContext(ctx context.Context) (Revision, bool) {
	r, ok := ctx.Value(contextKey{}).(Revision)
	return clone(r), ok
}
func Freeze(ctx context.Context, c *Cache) (context.Context, error) {
	if _, ok := FromContext(ctx); ok {
		return ctx, nil
	}
	r, err := c.CurrentJournalText()
	if err != nil {
		return ctx, err
	}
	return WithRevision(ctx, r), nil
}

// Scene instructions are shared by dedicated scene requests and voice suggestions.
func ScenePrompt(ctx context.Context) string {
	if r, ok := FromContext(ctx); ok && r.Policy.Journal != nil {
		return r.Policy.Journal.IllustrationSuggestionPrompt
	}
	return IllustrationSuggestionPrompt
}

func SceneListPrompt(ctx context.Context) string {
	return "每个画面沿用以下取材和描述规则。\n" + ScenePrompt(ctx) +
		"\n本次的输出字段是 illustrationSuggestions 数组，数量为 0 到 3。各项选用不同正文段落中的主要画面。不足三项时按实际数量返回，无合适画面时返回空数组。数组字段、数量和空值规则以本段为准。"
}

func TitlePrompt(ctx context.Context) string {
	if r, ok := FromContext(ctx); ok && r.Policy.Journal != nil && r.Policy.Journal.EntryTitlePrompt != "" {
		return r.Policy.Journal.EntryTitlePrompt
	}
	return EntryTitlePrompt
}
