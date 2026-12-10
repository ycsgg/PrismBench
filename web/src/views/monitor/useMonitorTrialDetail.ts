import { useEffect, useState } from 'react';
import type React from 'react';
import type { Deliverable, Observation, Trial } from '../../types/prism';
import {
  createTrialObservation,
  getTrialDeliverables,
  getTrialObservations,
} from '../../utils/apiClient';

export interface MonitorTrialDetailState {
  deliverables: Deliverable[];
  observations: Observation[];
  loading: boolean;
  humanScore: number;
  humanPassed: boolean;
  humanRationale: string;
  submittingObs: boolean;
  obsError: string | null;
  setHumanScore: (v: number) => void;
  setHumanPassed: (v: boolean) => void;
  setHumanRationale: (v: string) => void;
  handleSubmitObservation: (e: React.FormEvent) => Promise<void>;
}

export function useMonitorTrialDetail(trial: Trial | null): MonitorTrialDetailState {
  const [deliverables, setDeliverables] = useState<Deliverable[]>([]);
  const [observations, setObservations] = useState<Observation[]>([]);
  const [loading, setLoading] = useState(false);

  const [humanScore, setHumanScore] = useState<number>(1.0);
  const [humanPassed, setHumanPassed] = useState<boolean>(true);
  const [humanRationale, setHumanRationale] = useState<string>('');
  const [submittingObs, setSubmittingObs] = useState(false);
  const [obsError, setObsError] = useState<string | null>(null);

  useEffect(() => {
    if (!trial) {
      setDeliverables([]);
      setObservations([]);
      return;
    }
    let cancelled = false;
    setLoading(true);
    setObsError(null);
    Promise.all([
      getTrialDeliverables(trial.id).catch(() => []),
      getTrialObservations(trial.id).catch(() => []),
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
  }, [trial?.id, trial?.status]);

  const handleSubmitObservation = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!trial) return;
    setSubmittingObs(true);
    setObsError(null);
    try {
      const created = await createTrialObservation(trial.id, {
        source: 'human',
        score: Math.max(0, Math.min(1, humanScore)),
        passed: humanPassed,
        rationale: humanRationale.trim() || undefined,
      });
      setObservations((prev) => [created, ...prev]);
      setHumanRationale('');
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
    humanScore,
    humanPassed,
    humanRationale,
    submittingObs,
    obsError,
    setHumanScore,
    setHumanPassed,
    setHumanRationale,
    handleSubmitObservation,
  };
}
