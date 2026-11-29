package server

// SetGoogleTokenURL points the Google token exchange at a test server.
func SetGoogleTokenURL(u string) (restore func()) {
	old := googleTokenURL
	googleTokenURL = u
	return func() { googleTokenURL = old }
}
