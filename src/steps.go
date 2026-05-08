package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"time"
)

const defaultStrideM = 0.75

type StepSyncRequest struct {
	SourceType string  `json:"source_type"`
	SyncType   string  `json:"sync_type"`
	StepCount  int     `json:"step_count"`
	DistanceM  int     `json:"distance_m"`
	StrideM    float64 `json:"stride_m"`
	CapturedAt string  `json:"captured_at"`
}

type StepSyncResponse struct {
	ProfileID          string  `json:"profile_id"`
	CharacterID        string  `json:"character_id"`
	StepSyncLogID      string  `json:"step_sync_log_id"`
	DailySummaryID     string  `json:"daily_summary_id"`
	RecordDate         string  `json:"record_date"`
	StepCount          int     `json:"step_count"`
	DistanceM          int     `json:"distance_m"`
	Agility            int     `json:"agility"`
	AttackDistanceM    float64 `json:"attack_distance_m"`
	AttackCountEarned  int     `json:"attack_count_earned"`
	AttackCountBalance int     `json:"attack_count_balance"`
	Token              string  `json:"token"`
}

type pocketBaseListResponse[T any] struct {
	Page       int `json:"page"`
	PerPage    int `json:"perPage"`
	TotalItems int `json:"totalItems"`
	TotalPages int `json:"totalPages"`
	Items      []T `json:"items"`
}

type characterRecord struct {
	ID                 string `json:"id"`
	ProfileID          string `json:"profile_id"`
	AttackCountBalance int    `json:"attack_count_balance"`
}

type characterStatsRecord struct {
	ID              string `json:"id"`
	CharacterID     string `json:"character_id"`
	BaseAgility     int    `json:"base_agility"`
	UpgradedAgility int    `json:"upgraded_agility"`
}

type stepSyncLogRecord struct {
	ID string `json:"id"`
}

type dailyStepSummaryRecord struct {
	ID                string `json:"id"`
	ProfileID         string `json:"profile_id"`
	RecordDate        string `json:"record_date"`
	TotalStepCount    int    `json:"total_step_count"`
	TotalDistanceM    int    `json:"total_distance_m"`
	AttackCountEarned int    `json:"attack_count_earned"`
}

func stepSyncHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}

	user, token, err := refreshAuth(r.Context(), r.Header.Get("Authorization"))
	if err != nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}

	var req StepSyncRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}

	response, err := processStepSync(r, user.ID, token, req)
	if err != nil {
		status := statusCodeForError(err, http.StatusBadRequest)
		writeJSON(w, status, map[string]string{"error": err.Error()})
		return
	}

	writeJSON(w, http.StatusOK, response)
}

func processStepSync(r *http.Request, profileID string, token string, req StepSyncRequest) (StepSyncResponse, error) {
	normalized, capturedAt, recordDate, err := normalizeStepSyncRequest(req)
	if err != nil {
		return StepSyncResponse{}, err
	}

	character, err := getCharacterByProfileID(r, token, profileID)
	if err != nil {
		return StepSyncResponse{}, fmt.Errorf("get character failed: %w", err)
	}

	stats, err := getCharacterStats(r, token, character.ID)
	if err != nil {
		return StepSyncResponse{}, fmt.Errorf("get character stats failed: %w", err)
	}

	agility := stats.BaseAgility + stats.UpgradedAgility
	attackDistanceM := getAttackDistanceM(agility)
	attackCountEarned := int(math.Floor(float64(normalized.DistanceM) / attackDistanceM))

	stepLog, err := createStepSyncLog(r, token, profileID, normalized, capturedAt)
	if err != nil {
		return StepSyncResponse{}, fmt.Errorf("create step sync log failed: %w", err)
	}

	dailySummary, err := upsertDailyStepSummary(r, token, profileID, recordDate, normalized, attackCountEarned)
	if err != nil {
		return StepSyncResponse{}, fmt.Errorf("save daily step summary failed: %w", err)
	}

	attackCountBalance := character.AttackCountBalance + attackCountEarned
	if err := updateCharacterAttackCount(r, token, character.ID, attackCountBalance); err != nil {
		return StepSyncResponse{}, fmt.Errorf("update character attack count failed: %w", err)
	}

	if attackCountEarned > 0 {
		if err := createAttackCountTransaction(r, token, character.ID, stepLog.ID, attackCountEarned, attackCountBalance); err != nil {
			return StepSyncResponse{}, fmt.Errorf("create resource transaction failed: %w", err)
		}
	}

	return StepSyncResponse{
		ProfileID:          profileID,
		CharacterID:        character.ID,
		StepSyncLogID:      stepLog.ID,
		DailySummaryID:     dailySummary.ID,
		RecordDate:         recordDate,
		StepCount:          normalized.StepCount,
		DistanceM:          normalized.DistanceM,
		Agility:            agility,
		AttackDistanceM:    round2(attackDistanceM),
		AttackCountEarned:  attackCountEarned,
		AttackCountBalance: attackCountBalance,
		Token:              token,
	}, nil
}

func normalizeStepSyncRequest(req StepSyncRequest) (StepSyncRequest, time.Time, string, error) {
	if req.SourceType == "" {
		req.SourceType = "sensor"
	}
	if req.SyncType == "" {
		req.SyncType = "realtime"
	}
	if req.SourceType != "sensor" && req.SourceType != "api" {
		return StepSyncRequest{}, time.Time{}, "", statusError{status: http.StatusBadRequest, message: "source_type must be sensor or api"}
	}
	if req.SyncType != "realtime" && req.SyncType != "periodic" {
		return StepSyncRequest{}, time.Time{}, "", statusError{status: http.StatusBadRequest, message: "sync_type must be realtime or periodic"}
	}
	if req.StepCount < 0 || req.DistanceM < 0 {
		return StepSyncRequest{}, time.Time{}, "", statusError{status: http.StatusBadRequest, message: "step_count and distance_m cannot be negative"}
	}
	if req.DistanceM == 0 && req.StepCount > 0 {
		strideM := req.StrideM
		if strideM == 0 {
			strideM = defaultStrideM
		}
		if strideM <= 0 {
			return StepSyncRequest{}, time.Time{}, "", statusError{status: http.StatusBadRequest, message: "stride_m must be greater than 0"}
		}
		req.DistanceM = int(math.Round(float64(req.StepCount) * strideM))
	}
	if req.StepCount == 0 && req.DistanceM == 0 {
		return StepSyncRequest{}, time.Time{}, "", statusError{status: http.StatusBadRequest, message: "step_count or distance_m is required"}
	}

	capturedAt := time.Now().UTC()
	if req.CapturedAt != "" {
		parsed, err := time.Parse(time.RFC3339, req.CapturedAt)
		if err != nil {
			return StepSyncRequest{}, time.Time{}, "", statusError{status: http.StatusBadRequest, message: "captured_at must be RFC3339 format"}
		}
		capturedAt = parsed.UTC()
	}

	return req, capturedAt, capturedAt.Format("2006-01-02"), nil
}

func getCharacterByProfileID(r *http.Request, token string, profileID string) (characterRecord, error) {
	filter := url.QueryEscape(fmt.Sprintf("profile_id=%q", profileID))
	resp, err := pocketBaseRequest(r.Context(), http.MethodGet, pocketBaseCollectionURL("characters")+"?filter="+filter+"&perPage=1", token, nil)
	if err != nil {
		return characterRecord{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return characterRecord{}, mapPocketBaseError(resp, "failed to find character")
	}

	var list pocketBaseListResponse[characterRecord]
	if err := json.NewDecoder(resp.Body).Decode(&list); err != nil {
		return characterRecord{}, errors.New("failed to parse character response")
	}
	if len(list.Items) == 0 {
		return characterRecord{}, statusError{status: http.StatusNotFound, message: "character not found"}
	}
	return list.Items[0], nil
}

func getCharacterStats(r *http.Request, token string, characterID string) (characterStatsRecord, error) {
	filter := url.QueryEscape(fmt.Sprintf("character_id=%q", characterID))
	resp, err := pocketBaseRequest(r.Context(), http.MethodGet, pocketBaseCollectionURL("character_stats")+"?filter="+filter+"&perPage=1", token, nil)
	if err != nil {
		return characterStatsRecord{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return characterStatsRecord{}, mapPocketBaseError(resp, "failed to find character stats")
	}

	var list pocketBaseListResponse[characterStatsRecord]
	if err := json.NewDecoder(resp.Body).Decode(&list); err != nil {
		return characterStatsRecord{}, errors.New("failed to parse character stats response")
	}
	if len(list.Items) == 0 {
		return characterStatsRecord{}, statusError{status: http.StatusNotFound, message: "character stats not found"}
	}
	return list.Items[0], nil
}

func createStepSyncLog(r *http.Request, token string, profileID string, req StepSyncRequest, capturedAt time.Time) (stepSyncLogRecord, error) {
	payload := map[string]any{
		"profile_id":      profileID,
		"source_type":     req.SourceType,
		"sync_type":       req.SyncType,
		"step_count":      req.StepCount,
		"distance_m":      req.DistanceM,
		"captured_at":     capturedAt.Format(time.RFC3339),
		"abnormal_flag":   false,
		"abnormal_reason": "",
	}

	resp, err := pocketBaseRequest(r.Context(), http.MethodPost, pocketBaseCollectionURL("step_sync_logs"), token, payload)
	if err != nil {
		return stepSyncLogRecord{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return stepSyncLogRecord{}, mapPocketBaseError(resp, "failed to create step sync log")
	}

	var record stepSyncLogRecord
	if err := json.NewDecoder(resp.Body).Decode(&record); err != nil {
		return stepSyncLogRecord{}, errors.New("failed to parse step sync log response")
	}
	return record, nil
}

func upsertDailyStepSummary(r *http.Request, token string, profileID string, recordDate string, req StepSyncRequest, attackCountEarned int) (dailyStepSummaryRecord, error) {
	summary, found, err := findDailyStepSummary(r, token, profileID, recordDate)
	if err != nil {
		return dailyStepSummaryRecord{}, err
	}

	payload := map[string]any{
		"profile_id":          profileID,
		"record_date":         recordDate,
		"total_step_count":    req.StepCount,
		"total_distance_m":    req.DistanceM,
		"attack_count_earned": attackCountEarned,
	}
	method := http.MethodPost
	url := pocketBaseCollectionURL("daily_step_summaries")

	if found {
		payload["total_step_count"] = summary.TotalStepCount + req.StepCount
		payload["total_distance_m"] = summary.TotalDistanceM + req.DistanceM
		payload["attack_count_earned"] = summary.AttackCountEarned + attackCountEarned
		method = http.MethodPatch
		url = pocketBaseRecordURL("daily_step_summaries", summary.ID)
	}

	resp, err := pocketBaseRequest(r.Context(), method, url, token, payload)
	if err != nil {
		return dailyStepSummaryRecord{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return dailyStepSummaryRecord{}, mapPocketBaseError(resp, "failed to save daily step summary")
	}

	var saved dailyStepSummaryRecord
	if err := json.NewDecoder(resp.Body).Decode(&saved); err != nil {
		return dailyStepSummaryRecord{}, errors.New("failed to parse daily step summary response")
	}
	return saved, nil
}

func findDailyStepSummary(r *http.Request, token string, profileID string, recordDate string) (dailyStepSummaryRecord, bool, error) {
	filter := url.QueryEscape(fmt.Sprintf("profile_id=%q && record_date=%q", profileID, recordDate))
	resp, err := pocketBaseRequest(r.Context(), http.MethodGet, pocketBaseCollectionURL("daily_step_summaries")+"?filter="+filter+"&perPage=1", token, nil)
	if err != nil {
		return dailyStepSummaryRecord{}, false, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return dailyStepSummaryRecord{}, false, mapPocketBaseError(resp, "failed to find daily step summary")
	}

	var list pocketBaseListResponse[dailyStepSummaryRecord]
	if err := json.NewDecoder(resp.Body).Decode(&list); err != nil {
		return dailyStepSummaryRecord{}, false, errors.New("failed to parse daily step summary response")
	}
	if len(list.Items) == 0 {
		return dailyStepSummaryRecord{}, false, nil
	}
	return list.Items[0], true, nil
}

func updateCharacterAttackCount(r *http.Request, token string, characterID string, balance int) error {
	resp, err := pocketBaseRequest(r.Context(), http.MethodPatch, pocketBaseRecordURL("characters", characterID), token, map[string]any{
		"attack_count_balance": balance,
	})
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return mapPocketBaseError(resp, "failed to update character attack count")
	}
	return nil
}

func createAttackCountTransaction(r *http.Request, token string, characterID string, sourceID string, amount int, balanceAfter int) error {
	resp, err := pocketBaseRequest(r.Context(), http.MethodPost, pocketBaseCollectionURL("resource_transactions"), token, map[string]any{
		"character_id":     characterID,
		"resource_type":    "attack_count",
		"transaction_type": "earn",
		"amount":           amount,
		"balance_after":    balanceAfter,
		"source_type":      "step",
		"source_id":        sourceID,
		"reason":           "step distance converted to attack count",
	})
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return mapPocketBaseError(resp, "failed to create resource transaction")
	}
	return nil
}

func getAttackDistanceM(agility int) float64 {
	agi := float64(agility)
	return 100 - 50*(agi/(agi+100))
}

func round2(value float64) float64 {
	return math.Round(value*100) / 100
}
