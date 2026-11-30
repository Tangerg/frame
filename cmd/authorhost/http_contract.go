package main

import (
	"net/http"
	"reflect"

	"github.com/Tangerg/frame/browser"
	browserauthor "github.com/Tangerg/frame/examples/authoring/browser"
)

var activationHTTP = browserauthor.ActivationHTTP()

var activityHTTP = browser.HTTPOperation{
	Name: "activity", Method: http.MethodGet, Path: string(activityPath),
	SuccessStatus: http.StatusOK, Output: reflect.TypeFor[ActivityView](),
}

var sealRealmHTTP = browserauthor.SealHTTP()
