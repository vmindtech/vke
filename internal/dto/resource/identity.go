package resource

type GetProjectDetailsResponse struct {
	Project Project `json:"project"`
}

type Project struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type CreateApplicationCredentialResponse struct {
	Credential Credential `json:"application_credential"`
}

type Credential struct {
	ID     string `json:"id"`
	Secret string `json:"secret"`
}

type GetTokenDetailsResponse struct {
	Token Token `json:"token"`
}

// Token is the part of Keystone's token validation answer VKE authorizes on. Project is empty for
// unscoped, domain-scoped and system-scoped tokens; Roles are the user's roles in that scope.
type Token struct {
	User    User        `json:"user"`
	Project Project     `json:"project"`
	Roles   []TokenRole `json:"roles"`
}

type User struct {
	ID string `json:"id"`
}

type TokenRole struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}
