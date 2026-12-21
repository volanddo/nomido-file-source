package svc

import (
	"context"
	"strings"
	"testing"
	"time"

	userv1beta1 "github.com/cs3org/go-cs3apis/cs3/identity/user/v1beta1"
	provider "github.com/cs3org/go-cs3apis/cs3/storage/provider/v1beta1"
	"google.golang.org/protobuf/types/known/timestamppb"

	searchmsg "github.com/opencloud-eu/opencloud/protogen/gen/opencloud/messages/search/v0"
	"github.com/opencloud-eu/opencloud/services/webdav/pkg/thumbnail"
)

func TestNomidoMatchProps(t *testing.T) {
	user := &userv1beta1.User{Id: &userv1beta1.UserId{OpaqueId: "user-1"}}
	now := timestamppb.New(time.Date(2026, 12, 16, 8, 0, 0, 0, time.UTC))

	makeMatch := func(id, name string, count uint32, kind string) *searchmsg.Match {
		return &searchmsg.Match{
			Score: 0.032,
			Entity: &searchmsg.Entity{
				Id: &searchmsg.ResourceID{
					StorageId: "storage-1",
					SpaceId:   "space-1",
					OpaqueId:  id,
				},
				Ref: &searchmsg.Reference{
					ResourceId: &searchmsg.ResourceID{
						StorageId: "storage-1",
						SpaceId:   "space-1",
						OpaqueId:  "space-1",
					},
					Path: "./" + name,
				},
				Name:             name,
				MimeType:         "text/plain",
				Size:             128,
				Type:             uint64(provider.ResourceType_RESOURCE_TYPE_FILE),
				LastModifiedTime: now,
				NomidoMatchCount: count,
				NomidoMatchKind:  kind,
			},
		}
	}

	t.Run("present when NomidoMatchKind is set", func(t *testing.T) {
		matches := []*searchmsg.Match{
			makeMatch("file-1", "report.txt", 3, "both"),
			makeMatch("file-2", "notes.txt", 0, "meaning"),
		}
		raw, err := multistatusResponse(context.Background(), "", "https://cloud.example", matches, user, thumbnail.SourceTypes{})
		if err != nil {
			t.Fatalf("multistatusResponse failed: %v", err)
		}
		xmlStr := string(raw)
		for _, want := range []string{
			"<oc:nomido-match-count>3</oc:nomido-match-count>",
			"<oc:nomido-match-kind>both</oc:nomido-match-kind>",
			"<oc:nomido-match-count>0</oc:nomido-match-count>",
			"<oc:nomido-match-kind>meaning</oc:nomido-match-kind>",
		} {
			if !strings.Contains(xmlStr, want) {
				t.Fatalf("expected %q in REPORT XML, got:\n%s", want, xmlStr)
			}
		}
	})

	t.Run("absent when NomidoMatchKind is empty", func(t *testing.T) {
		matches := []*searchmsg.Match{
			makeMatch("file-3", "plain.txt", 0, ""),
		}
		raw, err := multistatusResponse(context.Background(), "", "https://cloud.example", matches, user, thumbnail.SourceTypes{})
		if err != nil {
			t.Fatalf("multistatusResponse failed: %v", err)
		}
		xmlStr := string(raw)
		for _, unwanted := range []string{
			"oc:nomido-match-count",
			"oc:nomido-match-kind",
		} {
			if strings.Contains(xmlStr, unwanted) {
				t.Fatalf("did not expect %q in REPORT XML, got:\n%s", unwanted, xmlStr)
			}
		}
	})
}
