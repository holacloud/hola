package deploy

import (
	"fmt"
	"os"
	"strings"

	"github.com/holacloud/hola/internal/credentials"
	"github.com/holacloud/hola/internal/manifest"
	"github.com/holacloud/hola/internal/platform"
)

// ProjectSource tells who decided the project of a command.
type ProjectSource string

const (
	FromAPIKeyEnv ProjectSource = "HOLA_API_KEY"    // the project of that key
	FromManifest  ProjectSource = "hola.yaml"       // project_id of the environment
	FromProjEnv   ProjectSource = "HOLA_PROJECT_ID" // the variable
	FromFolder    ProjectSource = "folder"          // hola login in this folder or in a parent
	FromDefault   ProjectSource = "default"         // the last login of the domain
)

// Selection is the platform and the project a command works on.
type Selection struct {
	Endpoint platform.Endpoint
	// ProjectID is empty when only the key in use knows it.
	ProjectID string
	Source    ProjectSource
	// Folder is the associated folder (FromFolder).
	Folder string
	// Warning: hola.yaml and the folder disagree.
	Warning string
}

// Select decides the platform and the project, in this order: flag --domain,
// HOLA_API_KEY and HOLA_DOMAIN; env, the environment of hola.yaml (nil
// without one); the association of dir or of its closest parent (hola
// login); the last login of the domain.
func Select(dir, domainFlag string, env *manifest.Environment) Selection {
	domain, project := "", strings.TrimSpace(os.Getenv(manifest.ProjectEnvVar))
	s := Selection{Source: FromDefault}
	if project != "" {
		s.Source = FromProjEnv
	}
	if env != nil {
		domain = env.Domain
		if env.ProjectID != "" {
			project, s.Source = env.ProjectID, FromManifest
		}
	}
	domainGiven := domain != "" || strings.TrimSpace(os.Getenv("HOLA_DOMAIN")) != ""
	s.Endpoint = platform.ResolveEndpoint(domain)
	if domainFlag != "" {
		s.Endpoint = platform.ResolveEndpoint(domainFlag)
		s.Endpoint.Domain = strings.ToLower(domainFlag) // also over HOLA_DOMAIN
		domainGiven = true
	}
	s.ProjectID = project
	if os.Getenv("HOLA_API_KEY") != "" || os.Getenv("HOLA_API_SECRET") != "" {
		if project == "" {
			s.Source = FromAPIKeyEnv
		}
		return s
	}

	folder, assoc, ok := folderOf(dir)
	if !ok || (domainGiven && assoc.Domain != s.Endpoint.Domain) {
		return s // nothing about this platform
	}
	switch project {
	case "":
		s.ProjectID, s.Source, s.Folder = assoc.ProjectID, FromFolder, folder
	case assoc.ProjectID:
	default:
		if s.Source == FromManifest {
			s.Warning = fmt.Sprintf("hola.yaml says %s and the folder %q is associated with %s: using hola.yaml", project, folder, assoc.ProjectID)
		}
		return s
	}
	if !domainGiven {
		s.Endpoint.Domain = assoc.Domain
	}
	return s
}

func folderOf(dir string) (string, credentials.Directory, bool) {
	f, err := credentials.Load()
	if err != nil || len(f.Directories) == 0 {
		return "", credentials.Directory{}, false
	}
	real, err := credentials.RealDir(dir)
	if err != nil {
		return "", credentials.Directory{}, false
	}
	return f.Closest(real)
}
