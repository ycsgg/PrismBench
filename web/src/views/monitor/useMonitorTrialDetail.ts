import { useEffect, useMemo, useState } from 'react';
import type React from 'react';
import type {
  Deliverable,
  EvalMetricSpec,
  EvaluationSpec,
  EvaluatorSpec,
  MetricValue,
  Observation,
  Trial,
} from '../../types/prism';
import {
  createTrialObservation,
  getTrialDeliverables,
  getTrialObservations,
} from '../../utils/apiClient';

export type HumanVerdictChoice = 'none' | 'pass' | 'fail';

export interface MonitorTrialDetailState {
  deliverables: Deliverable[];
  observations: Observation[];
  loading: boolean;
  humanScoreText: string;
  humanVerdict: HumanVerdictChoice;
  humanRationale: string;
  selectedEvaluatorId: string;
  availableHumanEvaluators: EvaluatorSpec[];
  activeDimensions: EvalMetricSpec[];
  dimensionValues: Record<string, string>;
  submittingObs: boolean;
  obsError: string | null;
  setHumanScoreText: (v: string) => void;
  setHumanVerdict: (v: HumanVerdictChoice) => void;
  setHumanRationale: (v: string) => void;
  setSelectedEvaluatorId: (v: string) => void;
  setDimensionValue: (dimName: string, value: string) => void;
  handleSubmitObservation: (e: React.FormEvent) => Promise<void>;
}

export function useMonitorTrialDetail(
  trial: Trial | null,
  opts?: {
    attemptId?: string | null;
    evaluationSpec?: EvaluationSpec | null;
    onObservationCreated?: () => void;
  }
): MonitorTrialDetailState {
  const attemptId = opts?.attemptId ?? null;
  const evaluationSpec = opts?.evaluationSpec ?? null;
  const onObservationCreated = opts?.onObservationCreated;

  const [deliverables, setDeliverables] = useState<Deliverable[]>([]);
  const [observations, setObservations] = useState<Observation[]>([]);
  const [loading, setLoading] = useState(false);

  const [humanScoreText, setHumanScoreText] = useState<string>('');
  const [humanVerdict, setHumanVerdict] = useState<HumanVerdictChoice>('pass');
  const [humanRationale, setHumanRationale] = useState<string>('');
  const [selectedEvaluatorId, setSelectedEvaluatorId] = useState<string>('human:default');
  const [dimensionValues, setDimensionValues] = useState<Record<string, string>>({});
  const [submittingObs, setSubmittingObs] = useState(false);
  const [obsError, setObsError] = useState<string | null>(null);

  const availableHumanEvaluators = useMemo<EvaluatorSpec[]>(() => {
    const list = evaluationSpec?.evaluators ?? [];
    const humanOnes = list.filter((ev) => ev.type === 'human');
    if (humanOnes.length > 0) return humanOnes;
    // Also surface evaluators that define explicit dimensions for manual override
    return list.filter((ev) => Array.isArray(ev.dimensions) && ev.dimensions.length > 0);
  }, [evaluationSpec]);

  const activeEvaluator = useMemo(
    () => availableHumanEvaluators.find((ev) => ev.id === selectedEvaluatorId) ?? null,
    [availableHumanEvaluators, selectedEvaluatorId]
  );

  const activeDimensions = useMemo<EvalMetricSpec[]>(() => {
    if (activeEvaluator?.dimensions && activeEvaluator.dimensions.length > 0) {
      return activeEvaluator.dimensions;
    }
    return [];
  }, [activeEvaluator]);

  useEffect(() => {
    if (availableHumanEvaluators.length > 0) {
      const preferred =
        availableHumanEvaluators.find((ev) => ev.type === 'human') ??
        availableHumanEvaluators[0];
      setSelectedEvaluatorId(preferred.id);
    } else {
      setSelectedEvaluatorId('human:default');
    }
    setDimensionValues({});
  }, [trial?.id, availableHumanEvaluators]);

  useEffect(() => {
    if (!trial) {
      setDeliverables([]);
      setObservations([]);
      return;
    }
    // Default verdict to 'none' for non-binary evaluated tasks with metrics/dimensions
    const rewardSt = (trial.reward?.status ?? '').toLowerCase();
    if (rewardSt === 'evaluated' || activeDimensions.length > 0) {
      setHumanVerdict('none');
      setHumanScoreText('');
    } else {
      setHumanVerdict('pass');
      setHumanScoreText('');
    }

    let cancelled = false;
    setLoading(true);
    setObsError(null);
    Promise.all([
      getTrialDeliverables(trial.id, attemptId || undefined).catch(() => []),
      getTrialObservations(trial.id, attemptId || undefined).catch(() => []),
    ])
      .then(([delivs, obs]) => {
        if (cancelled) return;
        setDeliverables(delivs);
        setObservations(obs);
      })
      .finally(() => {
        if (!cancelled) setLoading(false);
      });
    return () => {
      cancelled = true;
    };
  }, [trial?.id, trial?.status, trial?.active_attempt_id, attemptId]);

  const setDimensionValue = (dimName: string, value: string) => {
    setDimensionValues((prev) => ({ ...prev, [dimName]: value }));
  };

  const handleSubmitObservation = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!trial) return;
    setSubmittingObs(true);
    setObsError(null);
    try {
      const trimmedScore = humanScoreText.trim();
      let parsedScore: number | null = null;
      if (trimmedScore !== '') {
        const num = Number(trimmedScore);
        if (!Number.isFinite(num)) {
          setObsError('Score must be a valid finite number');
          setSubmittingObs(false);
          return;
        }
        parsedScore = num;
      }

      const metrics: Record<string, MetricValue> = {};
      for (const dim of activeDimensions) {
        const key = (dim.name || dim.label || '').trim();
        if (!key) continue;
        const raw = dimensionValues[key];
        if (raw === undefined || raw === '') continue;
        const kind = (dim.kind || 'number').toLowerCase();
        if (kind === 'bool') {
          metrics[key] = {
            kind: 'bool',
            bool: raw === 'true',
            is_gate: dim.is_gate,
            evaluator_id: selectedEvaluatorId || undefined,
          };
        } else if (kind === 'category' || kind === 'text') {
          metrics[key] = {
            kind: kind === 'category' ? 'category' : 'text',
            text: raw,
            evaluator_id: selectedEvaluatorId || undefined,
          };
        } else {
          const num = Number(raw);
          if (Number.isFinite(num)) {
            metrics[key] = {
              kind: 'number',
              number: num,
              unit: dim.unit,
              direction: dim.direction,
              min: dim.min,
              max: dim.max,
              baseline: dim.baseline,
              is_gate: dim.is_gate,
              evaluator_id: selectedEvaluatorId || undefined,
            };
          }
        }
      }

      const passedVal: boolean | null =
        humanVerdict === 'pass' ? true : humanVerdict === 'fail' ? false : null;

      const created = await createTrialObservation(trial.id, {
        source: 'human',
        evaluator_id: selectedEvaluatorId || 'human:default',
        input_scope: 'deliverables',
        score: parsedScore,
        passed: passedVal,
        metrics: Object.keys(metrics).length > 0 ? metrics : undefined,
        rationale: humanRationale.trim() || undefined,
      });
      setObservations((prev) => [created, ...prev]);
      setHumanRationale('');
      onObservationCreated?.();
    } catch (err) {
      setObsError(err instanceof Error ? err.message : 'Submit failed');
    } finally {
      setSubmittingObs(false);
    }
  };

  return {
    deliverables,
    observations,
    loading,
    humanScoreText,
    humanVerdict,
    humanRationale,
    selectedEvaluatorId,
    availableHumanEvaluators,
    activeDimensions,
    dimensionValues,
    submittingObs,
    obsError,
    setHumanScoreText,
    setHumanVerdict,
    setHumanRationale,
    setSelectedEvaluatorId,
    setDimensionValue,
    handleSubmitObservation,
  };
}
