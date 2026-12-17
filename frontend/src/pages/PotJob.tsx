import React, { useState, useEffect } from 'react';
import { useParams, useNavigate } from 'react-router-dom';
import {
  Box,
  Button,
  Alert,
  CircularProgress,
  ToggleButton,
  ToggleButtonGroup,
} from '@mui/material';
import { ArrowBack as ArrowBackIcon } from '@mui/icons-material';
import { useTranslation } from 'react-i18next';
import { EntityLink, PageHeader } from '../components/ui';
import { ROUTES } from '../constants/routes';
import PotTable from '../components/pot/PotTable';
import { potService } from '../services/pot';
import { api } from '../services/api';

interface JobExecution {
  id: string;
  name: string;
  hashlist_id: number;
}

type PotJobView = 'job' | 'hashlist';

export default function PotJob() {
  const { t } = useTranslation('pot');
  const { id } = useParams<{ id: string }>();
  const navigate = useNavigate();
  const [jobName, setJobName] = useState<string>('');
  const [hashlistId, setHashlistId] = useState<number | null>(null);
  const [view, setView] = useState<PotJobView>('job');
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);

  useEffect(() => {
    // Guard against a stale response applying if the component stays mounted across job
    // routes (e.g. reduced-motion history nav) and an earlier job's request resolves last.
    let cancelled = false;
    const loadJobInfo = async () => {
      if (!id) return;

      try {
        setLoading(true);
        const response = await api.get<JobExecution>(`/api/jobs/${id}`);
        if (cancelled) return;
        setJobName(response.data.name);
        setHashlistId(response.data.hashlist_id ?? null);
      } catch (err) {
        if (cancelled) return;
        console.error('Error loading job info:', err);
        setError(t('errors.loadJobFailed') as string);
      } finally {
        if (!cancelled) setLoading(false);
      }
    };

    loadJobInfo();
    return () => {
      cancelled = true;
    };
  }, [id, t]);

  // Reset to the default (job-only) scope whenever the job changes, in case the page stays
  // mounted across routes (reduced-motion history nav) and would otherwise keep the prior view.
  useEffect(() => {
    setView('job');
  }, [id]);

  const fetchData = async (limit: number, offset: number, search?: string) => {
    if (!id) throw new Error('No job ID provided');
    if (view === 'hashlist') {
      if (!hashlistId) throw new Error('No hashlist ID available');
      return await potService.getPotByHashlist(String(hashlistId), { limit, offset, search });
    }
    return await potService.getPotByJob(id, { limit, offset, search });
  };

  const handleViewChange = (_: React.MouseEvent<HTMLElement>, newValue: PotJobView | null) => {
    if (newValue) setView(newValue);
  };

  const handleBack = () => {
    navigate(id ? ROUTES.job(id!) : ROUTES.pot);
  };

  if (loading) {
    return (
      <Box sx={{ p: 3 }}>
        <Box display="flex" justifyContent="center" alignItems="center" minHeight={400}>
          <CircularProgress />
        </Box>
      </Box>
    );
  }

  if (error) {
    return (
      <Box sx={{ p: 3 }}>
        <Alert severity="error">{error}</Alert>
        <Box sx={{ mt: 2 }}>
          <Button startIcon={<ArrowBackIcon />} onClick={handleBack}>
            {t('navigation.backToSource') as string}
          </Button>
        </Box>
      </Box>
    );
  }

  const displayName = jobName || t('job.defaultName', { id }) as string;
  const isJobView = view === 'job';

  return (
    <Box sx={{ p: 3 }}>
      <PageHeader
        title={t('job.title', { jobName: displayName }) as string}
        description={
          <>
            {t('sourceLabel.job', 'Job') as string}:{' '}
            <EntityLink type="job" id={id} label={displayName || id} />
          </>
        }
        backTo={ROUTES.job(id!)}
        breadcrumbs={[
          { label: t('breadcrumb', 'Cracked hashes') as string, to: ROUTES.pot },
          { label: displayName || id, to: ROUTES.job(id!) },
        ]}
      />

      <Box sx={{ mb: 2 }}>
        <ToggleButtonGroup
          size="small"
          exclusive
          value={view}
          onChange={handleViewChange}
          aria-label={t('job.viewToggle.label') as string}
        >
          <ToggleButton value="job" aria-label={t('job.viewToggle.jobOnly') as string}>
            {t('job.viewToggle.jobOnly') as string}
          </ToggleButton>
          <ToggleButton
            value="hashlist"
            disabled={!hashlistId}
            aria-label={t('job.viewToggle.allHashlist') as string}
          >
            {t('job.viewToggle.allHashlist') as string}
          </ToggleButton>
        </ToggleButtonGroup>
      </Box>

      {/* key={view} remounts the table on toggle so it re-fetches for the selected scope */}
      <PotTable
        key={view}
        title={
          isJobView
            ? (t('job.tableTitle', { jobName: displayName }) as string)
            : (t('job.tableTitleHashlistView', { jobName: displayName }) as string)
        }
        fetchData={fetchData}
        contextType={isJobView ? 'job' : 'hashlist'}
        contextName={displayName}
        contextId={isJobView ? id : hashlistId ? String(hashlistId) : undefined}
      />
    </Box>
  );
}
