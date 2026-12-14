package commands

import (
	"context"
	"strings"
	"time"

	"github.com/ChocolateNao/darktide-mod-manager/pkg/api"
	"github.com/ChocolateNao/darktide-mod-manager/pkg/domain"
	appErrors "github.com/ChocolateNao/darktide-mod-manager/pkg/errors"
)

// P2PShareCommands is peer-to-peer sharing as a frontend drives it. The flow is
// four separate calls, because a share is a conversation between two people not
// necessarily at their computers at the same moment. Nothing is received or
// installed until the recipient has previewed and decided, which makes declining
// a real option.
type P2PShareCommands struct {
	*base
}

func NewP2PShareCommands(deps Deps) *P2PShareCommands {
	return &P2PShareCommands{base: newBase(deps)}
}

func newP2PShareCommands(b *base) *P2PShareCommands {
	return &P2PShareCommands{base: b}
}

// CreateShare packs the given mods and returns the offer link to hand out.
func (c *P2PShareCommands) CreateShare(
	modIDs []string,
	expiresAt string,
	senderName string,
	stunServers []string,
) (*api.P2PShareLink, error) {
	client, ctx, cancel, err := c.ready()
	if err != nil {
		return nil, err
	}
	defer cancel()

	mods, err := c.resolveMods(ctx, client, modIDs)
	if err != nil {
		return nil, err
	}

	opts, err := createOptions(expiresAt, senderName, stunServers)
	if err != nil {
		return nil, err
	}

	link, err := client.CreateP2PShare(ctx, mods, opts)
	if err != nil {
		return nil, c.fail(err, "create a peer-to-peer share")
	}

	return link, nil
}

// createOptions turns the fields a frontend collects into service options. The
// expiry arrives as a string because a JavaScript date is a string; empty means no
// expiry, a permanent share, and the link says so.
func createOptions(
	expiresAt string,
	senderName string,
	stunServers []string,
) (domain.P2PCreateOptions, error) {
	opts := domain.P2PCreateOptions{SenderName: strings.TrimSpace(senderName)}

	if trimmed := strings.TrimSpace(expiresAt); trimmed != "" {
		when, err := time.Parse(time.RFC3339, trimmed)
		if err != nil {
			return domain.P2PCreateOptions{}, appErrors.New(appErrors.ErrCodeInvalidArgument,
				"expiry %q is not an RFC 3339 timestamp", expiresAt)
		}

		opts.ExpiresAt = &when
	}

	for _, server := range stunServers {
		if trimmed := strings.TrimSpace(server); trimmed != "" {
			opts.STUNServers = append(opts.STUNServers, trimmed)
		}
	}

	return opts, nil
}

// resolveMods turns the ids a frontend collected into the records the service
// packs. Re-reading them here builds the archives from what is on disk now.
func (c *P2PShareCommands) resolveMods(
	ctx context.Context,
	client *api.Client,
	modIDs []string,
) ([]domain.Mod, error) {
	if len(modIDs) == 0 {
		return nil, appErrors.New(
			appErrors.ErrCodeInvalidArgument,
			"select at least one mod to share",
		)
	}

	mods := make([]domain.Mod, 0, len(modIDs))

	for _, id := range modIDs {
		mod, err := client.GetMod(ctx, strings.TrimSpace(id))
		if err != nil {
			return nil, c.fail(err, "read mod %q", id)
		}

		mods = append(mods, *mod)
	}

	return mods, nil
}

// PreviewShare describes an offer without connecting to anybody, so a decline is
// informed: it reports the mods, their sizes, fallback download locations and
// whether the link has expired.
func (c *P2PShareCommands) PreviewShare(link string) (*api.P2PSharePreview, error) {
	client, ctx, cancel, err := c.ready()
	if err != nil {
		return nil, err
	}
	defer cancel()

	preview, err := client.PreviewP2PShare(ctx, strings.TrimSpace(link))
	if err != nil {
		return nil, c.fail(err, "preview the share")
	}

	return preview, nil
}

// AcceptShare answers an offer and returns the link to send back to the sender.
func (c *P2PShareCommands) AcceptShare(
	link string,
	receiverName string,
) (*api.P2PAnswerLink, error) {
	client, ctx, cancel, err := c.ready()
	if err != nil {
		return nil, err
	}
	defer cancel()

	answer, err := client.AcceptP2PShare(
		ctx,
		strings.TrimSpace(link),
		strings.TrimSpace(receiverName),
	)
	if err != nil {
		return nil, c.fail(err, "accept the share")
	}

	return answer, nil
}

// RejectShare declines an offer. The recipient gets nothing installed, and the
// sender is told why. The sender holds the connection, so this returns as soon as
// the link exists; use AwaitRejectedShare to learn whether it arrived.
func (c *P2PShareCommands) RejectShare(link string, reason string) (*api.P2PAnswerLink, error) {
	client, ctx, cancel, err := c.ready()
	if err != nil {
		return nil, err
	}
	defer cancel()

	answer, err := client.RejectP2PShare(
		ctx,
		strings.TrimSpace(link),
		strings.TrimSpace(reason),
	)
	if err != nil {
		return nil, c.fail(err, "reject the share")
	}

	return answer, nil
}

// AwaitRejectedShare reports whether a refusal the user already handed back
// reached the sender.
func (c *P2PShareCommands) AwaitRejectedShare(offerID string) error {
	client, ctx, cancel, err := c.ready()
	if err != nil {
		return err
	}
	defer cancel()

	if err := client.AwaitRejectedP2PShare(ctx, strings.TrimSpace(offerID)); err != nil {
		return c.fail(err, "deliver the refusal")
	}

	return nil
}

// SendShare completes a share the recipient accepted and transfers the archives.
func (c *P2PShareCommands) SendShare(offerID string, answerLink string) error {
	client, ctx, cancel, err := c.ready()
	if err != nil {
		return err
	}
	defer cancel()

	if err := client.SendP2PShare(
		ctx,
		strings.TrimSpace(offerID),
		strings.TrimSpace(answerLink),
	); err != nil {
		return c.fail(err, "send the share")
	}

	return nil
}

// ValidateAnswerShare checks an answer link against one offer without
// connecting, so the sender's paste field reports validity as the user types.
func (c *P2PShareCommands) ValidateAnswerShare(offerID string, answerLink string) error {
	client, ctx, cancel, err := c.ready()
	if err != nil {
		return err
	}
	defer cancel()

	if err := client.ValidateAnswerP2PShare(
		ctx,
		strings.TrimSpace(offerID),
		strings.TrimSpace(answerLink),
	); err != nil {
		return c.fail(err, "check the answer link")
	}

	return nil
}

// AwaitShare receives a share the user accepted, verifying every archive's
// hash before reporting success.
func (c *P2PShareCommands) AwaitShare(offerID string) error {
	client, ctx, cancel, err := c.ready()
	if err != nil {
		return err
	}
	defer cancel()

	if err := client.AwaitP2PShare(ctx, strings.TrimSpace(offerID)); err != nil {
		return c.fail(err, "receive the share")
	}

	return nil
}

// InstallShare installs the verified archives of a completed share. Enabling is a
// parameter: a share is mods the user picked to try, and some belong in the folder
// disabled.
func (c *P2PShareCommands) InstallShare(offerID string, enable bool) ([]api.Mod, error) {
	client, ctx, cancel, err := c.ready()
	if err != nil {
		return nil, err
	}
	defer cancel()

	opts := domain.InstallOptions{AutoInstall: enable}

	installed, err := client.InstallP2PShare(ctx, strings.TrimSpace(offerID), opts)
	if err != nil {
		return nil, c.fail(err, "install the share")
	}

	if installed == nil {
		return []api.Mod{}, nil
	}

	return installed, nil
}

// GetShareSession reports the state of one share, so a frontend can re-attach
// to a transfer after a reload without guessing.
func (c *P2PShareCommands) GetShareSession(offerID string) (*api.P2PShareSession, error) {
	client, ctx, cancel, err := c.ready()
	if err != nil {
		return nil, err
	}
	defer cancel()

	session, err := client.GetP2PShareSession(ctx, strings.TrimSpace(offerID))
	if err != nil {
		return nil, c.fail(err, "read the share session")
	}

	return session, nil
}

// ListShareSessions reports every share this manager knows about.
func (c *P2PShareCommands) ListShareSessions() ([]api.P2PShareSession, error) {
	client, ctx, cancel, err := c.ready()
	if err != nil {
		return nil, err
	}
	defer cancel()

	sessions, err := client.ListP2PShareSessions(ctx)
	if err != nil {
		return nil, c.fail(err, "list share sessions")
	}

	if sessions == nil {
		return []api.P2PShareSession{}, nil
	}

	return sessions, nil
}

// CancelShare abandons a share: the peer connection closes and the staged
// archives are deleted.
func (c *P2PShareCommands) CancelShare(offerID string) error {
	client, ctx, cancel, err := c.ready()
	if err != nil {
		return err
	}
	defer cancel()

	if err := client.CancelP2PShare(ctx, strings.TrimSpace(offerID)); err != nil {
		return c.fail(err, "cancel the share")
	}

	return nil
}

// DiscardShare drops a finished share's staged archives without installing them.
func (c *P2PShareCommands) DiscardShare(offerID string) error {
	client, ctx, cancel, err := c.ready()
	if err != nil {
		return err
	}
	defer cancel()

	if err := client.DiscardP2PShare(ctx, strings.TrimSpace(offerID)); err != nil {
		return c.fail(err, "discard the share")
	}

	return nil
}

// DefaultSTUNServers lists the STUN servers a share uses unless the user
// configured others. A frontend shows this next to the link it hands out: STUN is
// a third party the traffic touches, and a share is exactly the sort of thing a
// user is asked to trust blindly.
func (c *P2PShareCommands) DefaultSTUNServers() []string {
	client, _, cancel, err := c.ready()
	if err != nil {
		return nil
	}
	defer cancel()

	return client.DefaultSTUNServers()
}
