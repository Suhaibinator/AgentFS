package rest

// CloneWithHeader returns a client that sends value for the header name in
// place of the configured default, for requests that need another media
// type (such as a pull request diff). The endpoint, HTTP client and other
// headers, including credentials, are shared with c.
func (c *Client) CloneWithHeader(name, value string) *Client {
	headers := c.headers.Clone()
	headers.Set(name, value)
	return &Client{base: c.base, http: c.http, headers: headers}
}
