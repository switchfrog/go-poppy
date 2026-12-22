package poppy_test

import (
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"

	"github.com/switchfrog/go-poppy"
)

func ExampleNew() {
	d, err := poppy.New(poppy.Config{
		Organization: poppy.Organization{Name: "Example", Domain: "example.com"},
	})
	if err != nil {
		log.Fatal(err)
	}
	req := httptest.NewRequest("GET", "https://example.com/.well-known/poppy.json", nil)
	w := httptest.NewRecorder()
	d.Handler().ServeHTTP(w, req)
	fmt.Println(w.Body)
	// Output: {"protocol_version":"1.0","organization":{"name":"Example","domain":"example.com"},"web":{}}
}

func ExampleDiscovery_Middleware() {
	d, err := poppy.New(poppy.Config{
		Organization:     poppy.Organization{Name: "Example", Domain: "example.com"},
		ManageOAuthRoute: true,
	})
	if err != nil {
		log.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.Handle("/", http.FileServer(http.Dir("public")))
	log.Fatal(http.ListenAndServe("127.0.0.1:8080", d.Middleware(mux)))
}

func ExampleDiscovery_Handler() {
	d, err := poppy.New(poppy.Config{
		Organization: poppy.Organization{Name: "Example", Domain: "example.com"},
		OAuth:        &poppy.OAuth{Issuer: "https://auth.example.com"},
	})
	if err != nil {
		log.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.Handle("GET "+poppy.DiscoveryPath, d.Handler())
	// The application registers its own OAuth metadata handler.
}
