package audit

import (
	"context"
	"time"

	authnv1 "k8s.io/api/authentication/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/pscsmoke/cnpg-admin/internal/core/kube"
)

// WhoAmI returns the user name the API server authenticates for these
// clients (a SelfSubjectReview, like kubectl auth whoami). If the server
// does not answer, it returns "" and the record keeps the local account.
func WhoAmI(ctx context.Context, clients *kube.Clients) string {
	if clients == nil || clients.Kubernetes == nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	r, err := clients.Kubernetes.AuthenticationV1().SelfSubjectReviews().Create(ctx, &authnv1.SelfSubjectReview{}, metav1.CreateOptions{})
	if err != nil || r == nil {
		return ""
	}
	return r.Status.UserInfo.Username
}
