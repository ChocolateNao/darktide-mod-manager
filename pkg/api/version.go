package api

// Version is the manager version. Release builds set it with
// -ldflags -X github.com/ChocolateNao/darktide-mod-manager/pkg/api.Version.
var Version = "dev"

func (c *Client) Version() string {
	return Version
}
