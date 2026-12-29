package crusoe

import (
	"context"
	"fmt"
	"io"
	"os"
	"time"

	auth "github.com/crusoecloud/crusoe-cloud-controller-manager/internal/auth"
	client "github.com/crusoecloud/crusoe-cloud-controller-manager/internal/client"
	instances "github.com/crusoecloud/crusoe-cloud-controller-manager/internal/instances"
	"github.com/crusoecloud/crusoe-cloud-controller-manager/internal/routes"
	"k8s.io/client-go/informers"
	cloudprovider "k8s.io/cloud-provider"
	"k8s.io/klog/v2"
)

const (
	ProviderName = "crusoe"
	APIEndpoint  = "CRUSOE_API_ENDPOINT"
	// AccessKey and SecretKey are the cluster creator's user API keys.
	AccessKey = "CRUSOE_ACCESS_KEY"
	SecretKey = "CRUSOE_SECRET_KEY"
	// ClientID and ClientSecret are the cluster's IAM service account.
	// TokenURL and Audience say where and for which audience its tokens are
	// requested; they are required with a service account and ignored without.
	ClientID     = "CRUSOE_CLIENT_ID"
	ClientSecret = "CRUSOE_CLIENT_SECRET" //nolint:gosec // an environment variable name, not a secret
	TokenURL     = "CRUSOE_TOKEN_URL"     //nolint:gosec // an environment variable name, not a secret
	Audience     = "CRUSOE_AUDIENCE"

	userAgent = "crusoe-cloud-controller-manager/0.0.1"

	// startupLookupTimeout bounds the Crusoe API lookups done at startup (VPC
	// cidr, cluster location). Exceeding it is fatal like any other lookup
	// failure: the Deployment's crash-loop backoff is the retry.
	startupLookupTimeout = 30 * time.Second
)

type Cloud struct {
	crusoeInstances *instances.Instances
	apiClient       client.APIClient    // retained from newCloud for route wiring
	clusterName     string              // set by doInitializer before Initialize runs (section 8)
	routes          *routes.CloudRoutes // nil ⇒ overlay mode
}

// SetClusterName stashes the --cluster-name flag value, which Initialize does
// not receive but location resolution needs (section 8). doInitializer calls it before
// Initialize runs.
func (c *Cloud) SetClusterName(name string) { c.clusterName = name }

// DefaultClusterCIDR returns the value to use for --cluster-cidr: the flag
// value when set, otherwise (native routing mode only) the VPC network's CIDR
// fetched at startup, so the deployment never has to render the flag. The
// upstream route controller dies on an unparseable cluster cidr once Routes()
// is non-nil, and uses it only to scope deletions; the VPC CIDR covers every
// VPC prefix reservation, including ones added after cluster creation. A
// lookup failure is fatal (crash-loop backoff is the retry), matching the
// location lookup.
func (c *Cloud) DefaultClusterCIDR(flagValue string) string {
	if flagValue != "" || os.Getenv(routes.RoutingModeEnv) != routes.RoutingModeNative {
		return flagValue
	}

	ctx, cancel := context.WithTimeout(context.Background(), startupLookupTimeout)
	defer cancel()

	cidr, err := routes.ResolveClusterCIDRFromVPC(ctx, c.apiClient,
		os.Getenv(client.CrusoeProjectID), os.Getenv(routes.VPCIDEnv))
	if err != nil {
		klog.Fatalf("crusoe cluster cidr lookup from vpc failed "+
			"(set --cluster-cidr to override): %v", err)
	}
	klog.Infof("crusoe: defaulting --cluster-cidr to vpc cidr %s", cidr)

	return cidr
}

// revive:disable:unused-parameter
func (c *Cloud) Initialize(clientBuilder cloudprovider.ControllerClientBuilder, stop <-chan struct{}) {
	clientset := clientBuilder.ClientOrDie("crusoe-shared-informers")
	sharedInformer := informers.NewSharedInformerFactory(clientset, 0)
	sharedInformer.Start(nil)
	sharedInformer.WaitForCacheSync(nil)

	c.initRoutes(stop)
}

// initRoutes builds the CloudRoutes implementation in native mode, leaving
// c.routes nil in overlay mode. Native-mode construction failures are fatal
// (klog.Fatalf): the Deployment's crash-loop backoff is the retry, and this
// keeps cfg immutable before any controller starts (section 8).
func (c *Cloud) initRoutes(stop <-chan struct{}) {
	cfg, err := routes.LoadConfigFromEnv()
	if err != nil {
		klog.Fatalf("crusoe route config: %v", err) // partial env = misrender, fail fast
	}
	if cfg.RoutingMode != routes.RoutingModeNative {
		return // overlay: c.routes stays nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), startupLookupTimeout)
	defer cancel()

	loc, err := routes.ResolveLocationFromCluster(ctx, c.apiClient, cfg.ProjectID, c.clusterName)
	if err != nil {
		klog.Fatalf("crusoe cluster location lookup failed for %q "+
			"(--cluster-name must carry the Crusoe cluster id): %v", c.clusterName, err)
	}
	cfg.Location = loc

	sdnClient, closeSDN, err := routes.BuildSDNClient(cfg)
	if err != nil {
		klog.Fatalf("crusoe SDN client: %v", err)
	}
	if closeSDN != nil {
		go func() {
			<-stop
			if cerr := closeSDN(); cerr != nil {
				klog.ErrorS(cerr, "closing SDN connection")
			}
		}()
	}

	// The cluster object carries the external location name; the region
	// coordinator accepts internal names only.
	cfg.SDNLocation, err = sdnClient.ResolveLocation(ctx, cfg.Location)
	if err != nil {
		klog.Fatalf("crusoe SDN location lookup failed for %q: %v", cfg.Location, err)
	}
	klog.InfoS("resolved SDN location", "external", cfg.Location, "internal", cfg.SDNLocation)

	c.routes = routes.NewCloudRoutes(cfg, sdnClient, c.apiClient)
}

// SetInformers implements cloudprovider.InformerUser: it runs after Initialize
// and before any controller starts (section 8), so the node lister is always set and
// synced before the first ListRoutes.
func (c *Cloud) SetInformers(f informers.SharedInformerFactory) {
	if c.routes != nil {
		c.routes.SetNodeLister(f.Core().V1().Nodes().Lister())
	}
}

func (c *Cloud) LoadBalancer() (cloudprovider.LoadBalancer, bool) { return nil, false }

func (c *Cloud) Instances() (cloudprovider.Instances, bool) { return c.crusoeInstances, true }

func (c *Cloud) InstancesV2() (cloudprovider.InstancesV2, bool) { return c.crusoeInstances, true }

func (c *Cloud) Clusters() (cloudprovider.Clusters, bool) {
	return nil, false
}

func (c *Cloud) Routes() (cloudprovider.Routes, bool) {
	return c.routes, c.routes != nil
}

func (c *Cloud) Zones() (cloudprovider.Zones, bool) {
	return nil, false
}

func (c *Cloud) ProviderName() string { return ProviderName }

func (c *Cloud) HasClusterID() bool {
	return true
}

func RegisterCloudProvider() {
	cloudprovider.RegisterCloudProvider(ProviderName, func(io.Reader) (cloudprovider.Interface, error) {
		return newCloud()
	})
}

// newCloud builds the provider from the environment. An error is fatal:
// doInitializer exits, and the Deployment's crash-loop backoff is the retry.
func newCloud() (cloudprovider.Interface, error) {
	creds := credentialsFromEnv()
	// The token source keeps this context for every token refresh, so it must
	// live as long as the process.
	cc, err := auth.NewCrusoeClient(context.Background(), os.Getenv(APIEndpoint), &creds, userAgent)
	if err != nil {
		return nil, fmt.Errorf("crusoe api credentials: %w", err)
	}
	// Never log the secrets themselves.
	klog.InfoS("Crusoe API authentication", "mode", creds.Mode(),
		"serviceAccount", creds.HasServiceAccount(), "userKeys", creds.HasUserKeys(),
		"clientID", creds.ClientID, "tokenURL", creds.TokenURL, "audience", creds.Audience)

	apiClient := &client.APIClientImpl{
		CrusoeAPIClient: cc,
	}

	return &Cloud{
		crusoeInstances: instances.NewCrusoeInstances(apiClient),
		apiClient:       apiClient,
	}, nil
}

// credentialsFromEnv reads every credential variable. The Deployment reads
// the service account from optional Secret references, so a cluster without
// one sees empty strings, which count as unset.
func credentialsFromEnv() auth.Credentials {
	return auth.Credentials{
		AccessKey:    os.Getenv(AccessKey),
		SecretKey:    os.Getenv(SecretKey),
		ClientID:     os.Getenv(ClientID),
		ClientSecret: os.Getenv(ClientSecret),
		TokenURL:     os.Getenv(TokenURL),
		Audience:     os.Getenv(Audience),
	}
}
