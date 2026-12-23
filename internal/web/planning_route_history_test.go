package web

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"

	planningapplication "github.com/AkatukiSora/personal-os/internal/planning/application"
	planningdomain "github.com/AkatukiSora/personal-os/internal/planning/domain"
	"github.com/google/uuid"
)

// Contract: Issue #53 / planning-route-history-http.
// Why: A route's earlier versions must be reachable from the settings screen and restorable only as a new revision of that route, with stale forms, the current version and identity collisions refused.
// Risk: Restoring over a newer edit, onto another route's identity, or without the explicit warning changes every departure time that uses the route.
func TestRouteHistoryRestoresAsANewRevisionFromTheSettingsScreen(t *testing.T) {
	h := newPlanningSettingsHarness(t)
	h.loginOwner(t)
	service := planningapplication.NewPlanning(h.repository)
	ctx := context.Background()
	route, err := service.CreateRoute(ctx, planningdomain.RouteValues{OriginAlias: "Home", DestinationAlias: "Office", Transport: planningdomain.TransportWalk, TravelMinutes: 0})
	if err != nil {
		t.Fatal(err)
	}
	for _, minutes := range []planningdomain.Minutes{20, 30} {
		route, err = service.UpdateRoute(ctx, route.ID, route.Revision, planningdomain.RouteValues{OriginAlias: "Home", DestinationAlias: "Office", Transport: planningdomain.TransportWalk, TravelMinutes: minutes})
		if err != nil {
			t.Fatal(err)
		}
	}
	routePath := "/settings/planning/routes/" + route.ID.String()

	_, settings := h.page(t, "/settings/planning")
	if !strings.Contains(settings, `href="`+routePath+`"`) {
		t.Fatal("the settings screen does not link to the route's history")
	}
	status, body := h.page(t, routePath)
	if status != http.StatusOK || strings.Count(body, "class=\"route-version\"") != 3 || len(formsOf(t, body, routePath+"/restore", "")) != 2 {
		t.Fatalf("route history status = %d; want three versions and a restore form for the two older ones", status)
	}
	if !strings.Contains(body, "この経路の履歴もすべて削除され") || !strings.Contains(body, "予定別の値が優先されます") {
		t.Fatal("the route page did not warn that deleting removes its history and that per-event travel times win")
	}
	restore := formOf(t, body, routePath+"/restore", `name="target_revision" value="1"`)
	restore.Set("confirm", "yes")

	stale := url.Values{}
	for key, values := range restore {
		stale[key] = values
	}
	stale.Set("expected_revision", "2")
	if status, _, _ := h.submit(t, routePath+"/restore", stale); status != http.StatusConflict || h.repository.routes[route.ID].Revision != 3 {
		t.Fatalf("stale restore status = %d, want 409 with no change", status)
	}
	current := url.Values{}
	for key, values := range restore {
		current[key] = values
	}
	current.Set("target_revision", "3")
	if status, _, _ := h.submit(t, routePath+"/restore", current); status != http.StatusBadRequest {
		t.Fatalf("restoring the current version status = %d, want 400", status)
	}
	if status, _, location := h.submit(t, routePath+"/restore", restore); status != http.StatusSeeOther || location != routePath {
		t.Fatalf("restore status = %d, location %q", status, location)
	}
	restored := h.repository.routes[route.ID]
	if restored.Revision != 4 || restored.Values.TravelMinutes != 0 || len(h.repository.routeVersions[route.ID]) != 4 {
		t.Fatalf("restore did not add revision 4 with the explicit zero: %+v", restored)
	}

	// A version whose identity another route now uses cannot come back.
	rival, err := service.CreateRoute(ctx, planningdomain.RouteValues{OriginAlias: "Elsewhere", DestinationAlias: "Office", Transport: planningdomain.TransportWalk, TravelMinutes: 5})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.UpdateRoute(ctx, route.ID, restored.Revision, planningdomain.RouteValues{OriginAlias: "Moved", DestinationAlias: "Office", Transport: planningdomain.TransportWalk, TravelMinutes: 7}); err != nil {
		t.Fatal(err)
	}
	if _, err := service.UpdateRoute(ctx, rival.ID, rival.Revision, planningdomain.RouteValues{OriginAlias: "Home", DestinationAlias: "Office", Transport: planningdomain.TransportWalk, TravelMinutes: 5}); err != nil {
		t.Fatal(err)
	}
	_, body = h.page(t, routePath)
	collision := formOf(t, body, routePath+"/restore", `name="target_revision" value="1"`)
	collision.Set("confirm", "yes")
	if status, _, _ := h.submit(t, routePath+"/restore", collision); status != http.StatusConflict {
		t.Fatalf("restoring an identity another route uses status = %d, want 409", status)
	}
	if status, _ := h.page(t, "/settings/planning/routes/"+uuid.NewString()); status != http.StatusNotFound {
		t.Fatalf("history of an unknown route status = %d, want 404", status)
	}
	if status, _ := h.page(t, "/settings/planning/routes/"+strings.ToUpper(route.ID.String())); status != http.StatusBadRequest {
		t.Fatalf("history of a non-canonical route id status = %d, want 400", status)
	}
	if got := strconv.FormatInt(h.repository.routes[route.ID].Revision, 10); got != "5" {
		t.Fatalf("route revision = %s after refused restores, want 5", got)
	}
}
