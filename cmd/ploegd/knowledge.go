package main

import (
	"errors"
	"log/slog"
	"os"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/httpapi"
	"github.com/ploeg-hq/ploeg/pkg/httpclient"
	"github.com/ploeg-hq/ploeg/pkg/knowledgegraph"
	"github.com/ploeg-hq/ploeg/pkg/omnigraph"
	"github.com/ploeg-hq/ploeg/pkg/store"
)

// noteHome is where ploegd keeps Work Item Notes: its own database with
// PLOEG_NOTES=on (ADR-0212), else the Tenant's notes graph when one is named,
// else nowhere. Naming both is an error, because a Run reads one of them.
func noteHome(st *store.Store, graph *knowledgegraph.Notes) (httpapi.NoteGraph, error) {
	own, err := switchEnv("PLOEG_NOTES", false)
	switch {
	case err != nil:
		return nil, err
	case own && graph != nil:
		return nil, errors.New("PLOEG_NOTES=on keeps the notes in Ploeg's database: unset PLOEG_NOTES_GRAPH")
	case own:
		return store.Notebook{Store: st}, nil
	case graph != nil:
		return graph, nil
	}
	return nil, nil
}

// tenantGraphs wires the Tenant's notes graph (ADR-0088, ADR-0122) and
// reviewed knowledge graph (ADR-0087), with the review actor that writes
// accepted Client and Tenant promotions when PLOEG_OMNIGRAPH_REVIEW_TOKEN
// names one. Each is off unless named; a
// named graph needs the server and the run actor's token, and a server or
// token without any graph is an error, so a typo cannot silently turn
// knowledge off.
func tenantGraphs(log *slog.Logger) (*knowledgegraph.Notes, *knowledgegraph.Knowledge, error) {
	url := os.Getenv("PLOEG_OMNIGRAPH_URL")
	token := os.Getenv("PLOEG_OMNIGRAPH_RUN_TOKEN")
	notesGraph := os.Getenv("PLOEG_NOTES_GRAPH")
	knowledgeGraph := os.Getenv("PLOEG_KNOWLEDGE_GRAPH")
	if url == "" && token == "" && notesGraph == "" && knowledgeGraph == "" {
		return nil, nil, nil
	}
	if url == "" || token == "" || (notesGraph == "" && knowledgeGraph == "") {
		return nil, nil, errors.New("tenant knowledge needs PLOEG_OMNIGRAPH_URL, PLOEG_OMNIGRAPH_RUN_TOKEN and PLOEG_NOTES_GRAPH or PLOEG_KNOWLEDGE_GRAPH")
	}
	client := &omnigraph.Client{BaseURL: url, Token: token, HTTP: httpclient.New(30 * time.Second)}
	var notes *knowledgegraph.Notes
	var knowledge *knowledgegraph.Knowledge
	if notesGraph != "" {
		notes = &knowledgegraph.Notes{Client: client, Graph: notesGraph}
	}
	if knowledgeGraph != "" {
		knowledge = &knowledgegraph.Knowledge{Client: client, Graph: knowledgeGraph}
		if review := os.Getenv("PLOEG_OMNIGRAPH_REVIEW_TOKEN"); review != "" {
			knowledge.Review = &omnigraph.Client{BaseURL: url, Token: review, HTTP: httpclient.New(30 * time.Second)}
		}
	}
	log.Info("tenant knowledge", "notes_graph", notesGraph, "knowledge_graph", knowledgeGraph,
		"review_actor", knowledge != nil && knowledge.Review != nil)
	return notes, knowledge, nil
}
