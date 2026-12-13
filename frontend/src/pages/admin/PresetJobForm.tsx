import React, { useState, useEffect } from 'react';
import {
  Box,
  Typography,
  TextField,
  Button,
  FormControl,
  InputLabel,
  Select,
  MenuItem,
  Checkbox,
  FormControlLabel,
  SelectChangeEvent,
  Chip,
  OutlinedInput,
  FormHelperText,
  Grid,
  CircularProgress,
  Alert,
  Paper,
  Tooltip
} from '@mui/material';
import { useParams, useNavigate } from 'react-router-dom';
import { useTranslation } from 'react-i18next';
import { 
  getPresetJobFormData, 
  getPresetJob, 
  createPresetJob, 
  updatePresetJob 
} from '../../services/api';
import { getMaxPriorityForUsers } from '../../services/systemSettings';
import { getJobDefaultsForUsers } from '../../services/jobSettings';
import {
  PresetJob,
  PresetJobInput,
  PresetJobFormData,
  PresetJobApiData,
  AttackMode,
  WordlistBasic,
  RuleBasic,
  EngineId,
  JohnCompute
} from '../../types/adminJobs';
import BinaryVersionSelector from '../../components/common/BinaryVersionSelector';
import CharsetInputs from '../../components/common/CharsetInputs';
import { CustomCharset } from '../../types/customCharsets';
import { listGlobalCharsets } from '../../services/customCharsetService';
import { useEngines } from '../../hooks/useEngines';

const ITEM_HEIGHT = 48;
const ITEM_PADDING_TOP = 8;
const MenuProps = {
  PaperProps: {
    style: {
      maxHeight: ITEM_HEIGHT * 4.5 + ITEM_PADDING_TOP,
      width: 250,
    },
  },
};

// Initial form state with default values - chunk_size_seconds will be set dynamically
const getInitialFormState = (defaultChunkDuration: number = 300): PresetJobFormData => ({
  name: '',
  wordlist_ids: [],
  rule_ids: [],
  attack_mode: AttackMode.Straight,
  priority: '', // Empty string to show placeholder
  chunk_size_seconds: defaultChunkDuration,
  binary_version: 'default',
  allow_high_priority_override: false,
  mask: '',
  max_agents: 0,
  increment_mode: 'off',
  increment_min: undefined as number | undefined,
  increment_max: undefined as number | undefined,
  custom_charsets: null as Record<string, string> | null,
  custom_charset_file_ids: null as Record<string, string> | null,
  hex_charset: false,
  additional_args: '',
  cloud_burst_enabled: false,
  cloud_allow_community_hosts: false,
  cloud_max_instances: undefined as number | undefined,
  engine: 'hashcat' as EngineId,
  engine_options: {} as PresetJobFormData['engine_options']
});

const PresetJobFormPage: React.FC = () => {
  const { t } = useTranslation('admin');
  // John becomes selectable only once the backend gate is on. While it is off,
  // johnEnabled is false: no engine selector, no compute control, and the form
  // behaves exactly as it did before John (hashcat implied).
  const { johnEnabled } = useEngines();

  // Attack mode descriptions and requirements
  const attackModeInfo = {
    [AttackMode.Straight]: {
      name: t('presetJobs.form.attackModes.straight.name') as string,
      description: t('presetJobs.form.attackModes.straight.description') as string,
      wordlistRequirement: t('presetJobs.form.attackModes.straight.wordlistRequirement') as string,
      rulesRequirement: t('presetJobs.form.attackModes.straight.rulesRequirement') as string,
      maskRequirement: t('presetJobs.form.attackModes.straight.maskRequirement') as string
    },
    [AttackMode.Combination]: {
      name: t('presetJobs.form.attackModes.combination.name') as string,
      description: t('presetJobs.form.attackModes.combination.description') as string,
      wordlistRequirement: t('presetJobs.form.attackModes.combination.wordlistRequirement') as string,
      rulesRequirement: t('presetJobs.form.attackModes.combination.rulesRequirement') as string,
      maskRequirement: t('presetJobs.form.attackModes.combination.maskRequirement') as string
    },
    [AttackMode.BruteForce]: {
      name: t('presetJobs.form.attackModes.bruteForce.name') as string,
      description: t('presetJobs.form.attackModes.bruteForce.description') as string,
      wordlistRequirement: t('presetJobs.form.attackModes.bruteForce.wordlistRequirement') as string,
      rulesRequirement: t('presetJobs.form.attackModes.bruteForce.rulesRequirement') as string,
      maskRequirement: t('presetJobs.form.attackModes.bruteForce.maskRequirement') as string
    },
    [AttackMode.HybridWordlistMask]: {
      name: t('presetJobs.form.attackModes.hybridWordlistMask.name') as string,
      description: t('presetJobs.form.attackModes.hybridWordlistMask.description') as string,
      wordlistRequirement: t('presetJobs.form.attackModes.hybridWordlistMask.wordlistRequirement') as string,
      rulesRequirement: t('presetJobs.form.attackModes.hybridWordlistMask.rulesRequirement') as string,
      maskRequirement: t('presetJobs.form.attackModes.hybridWordlistMask.maskRequirement') as string
    },
    [AttackMode.HybridMaskWordlist]: {
      name: t('presetJobs.form.attackModes.hybridMaskWordlist.name') as string,
      description: t('presetJobs.form.attackModes.hybridMaskWordlist.description') as string,
      wordlistRequirement: t('presetJobs.form.attackModes.hybridMaskWordlist.wordlistRequirement') as string,
      rulesRequirement: t('presetJobs.form.attackModes.hybridMaskWordlist.rulesRequirement') as string,
      maskRequirement: t('presetJobs.form.attackModes.hybridMaskWordlist.maskRequirement') as string
    },
    [AttackMode.Association]: {
      name: t('presetJobs.form.attackModes.association.name') as string,
      description: t('presetJobs.form.attackModes.association.description') as string,
      wordlistRequirement: t('presetJobs.form.attackModes.association.wordlistRequirement') as string,
      rulesRequirement: t('presetJobs.form.attackModes.association.rulesRequirement') as string,
      maskRequirement: t('presetJobs.form.attackModes.association.maskRequirement') as string
    }
  };
  const { presetJobId } = useParams<{ presetJobId?: string }>();
  const navigate = useNavigate();
  const isEditing = Boolean(presetJobId);
  
  // Form state - initialize with a temporary default, will be updated after fetching settings
  const [formData, setFormData] = useState<PresetJobFormData>(getInitialFormState(300));
  const [defaultChunkDuration, setDefaultChunkDuration] = useState<number>(1200);
  
  // Form options from API
  const [wordlists, setWordlists] = useState<WordlistBasic[]>([]);
  const [rules, setRules] = useState<RuleBasic[]>([]);
  
  // Loading and error states
  const [loading, setLoading] = useState(true);
  const [submitting, setSubmitting] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [successMessage, setSuccessMessage] = useState<string | null>(null);
  const [maxPriority, setMaxPriority] = useState<number>(1000);
  const [maxAgentsLimit, setMaxAgentsLimit] = useState<number>(0); // 0 = no limit (GH #126)
  const [savedCharsets, setSavedCharsets] = useState<CustomCharset[]>([]);

  // Get current attack mode info
  const currentModeInfo = attackModeInfo[formData.attack_mode];

  // John is only selectable while the gate is on; drives mode/rule/binary gating.
  const isJohn = johnEnabled && formData.engine === 'john';

  // Rules offered for the selected engine. Dormant: unfiltered while John is off
  // (identical to pre-John). Once John is on, rules split by engine.
  const engineFilteredRules = React.useMemo(() => {
    if (!johnEnabled) return rules;
    if (formData.engine === 'john') return rules.filter(r => r.rule_type === 'john');
    return rules.filter(r => r.rule_type !== 'john');
  }, [rules, johnEnabled, formData.engine]);

  // Additional state for combination attack mode
  const [firstWordlist, setFirstWordlist] = useState<string>('');
  const [secondWordlist, setSecondWordlist] = useState<string>('');

  // Fetch form data and preset job if in edit mode
  useEffect(() => {
    const fetchData = async () => {
      try {
        setLoading(true);
        setError(null);
        
        // Fetch form options (wordlists, rules, binary versions), max priority, and job execution settings
        const [formDataResponse, maxPriorityResponse, jobDefaults, globalCharsets] = await Promise.all([
          getPresetJobFormData(),
          getMaxPriorityForUsers(),
          getJobDefaultsForUsers().catch(() => null), // Gracefully handle if settings fetch fails
          listGlobalCharsets().catch(() => [])
        ]);

        setSavedCharsets(globalCharsets);
        
        setMaxPriority(maxPriorityResponse.max_priority);
        
        // Set default chunk duration from system settings
        let systemDefaultChunkDuration = 1200; // fallback to 20 minutes
        if (jobDefaults?.default_chunk_duration) {
          systemDefaultChunkDuration = jobDefaults.default_chunk_duration;
        }
        setDefaultChunkDuration(systemDefaultChunkDuration);
        setMaxAgentsLimit(jobDefaults?.max_agents_limit ?? 0);

        if (!formDataResponse.wordlists?.length) {
          setError(t('presetJobs.form.errors.noWordlistsAvailable') as string);
          setLoading(false);
          return;
        }

        setWordlists(formDataResponse.wordlists);
        setRules(formDataResponse.rules || []);
        
        // If editing, fetch the preset job data
        if (isEditing && presetJobId) {
          try {
            const presetJob = await getPresetJob(presetJobId);
            setFormData({
              name: presetJob.name,
              // Convert string UUIDs to numbers for form handling
              wordlist_ids: presetJob.wordlist_ids.map(id => parseInt(id)),
              rule_ids: presetJob.rule_ids.map(id => parseInt(id)),
              attack_mode: presetJob.attack_mode,
              priority: presetJob.priority,
              chunk_size_seconds: presetJob.chunk_size_seconds,
              binary_version: presetJob.binary_version || 'default',
              allow_high_priority_override: presetJob.allow_high_priority_override,
              mask: presetJob.mask || '',
              max_agents: presetJob.max_agents || 0,
              increment_mode: presetJob.increment_mode || 'off',
              increment_min: presetJob.increment_min ?? undefined,
              increment_max: presetJob.increment_max ?? undefined,
              custom_charsets: presetJob.custom_charsets || null,
              custom_charset_file_ids: presetJob.custom_charset_files
                ? Object.fromEntries(Object.entries(presetJob.custom_charset_files).map(([slot, ref]) => [slot, ref.id]))
                : null,
              hex_charset: presetJob.hex_charset || false,
              additional_args: presetJob.additional_args || '',
              cloud_burst_enabled: presetJob.cloud_burst_enabled || false,
              cloud_allow_community_hosts: presetJob.cloud_allow_community_hosts || false,
              cloud_max_instances: presetJob.cloud_max_instances ?? undefined,
              engine: (presetJob.engine as EngineId) || 'hashcat',
              engine_options: presetJob.engine_options || {}
            });

            // Initialize combination wordlists if in combination mode
            if (presetJob.attack_mode === AttackMode.Combination) {
              if (presetJob.wordlist_ids?.length >= 1) {
                setFirstWordlist(presetJob.wordlist_ids[0]);
              }
              if (presetJob.wordlist_ids?.length >= 2) {
                setSecondWordlist(presetJob.wordlist_ids[1]);
              }
            }
          } catch (err) {
            console.error('Error fetching preset job:', err);
            setError(t('presetJobs.form.errors.loadFailed') as string);
          }
        } else {
          // For new jobs, set default chunk duration (binary_version already defaults to 'default')
          setFormData(prev => ({
            ...prev,
            chunk_size_seconds: systemDefaultChunkDuration
          }));
        }
        
        setLoading(false);
      } catch (err) {
        console.error('Error fetching form data:', err);
        setError(t('presetJobs.form.errors.loadFormDataFailed') as string);
        setLoading(false);
      }
    };

    fetchData();
  }, [isEditing, presetJobId]);

  // Handle form field changes
  const handleChange = (e: React.ChangeEvent<HTMLInputElement>) => {
    const { name, value, type, checked } = e.target;
    
    let convertedValue: any = type === 'checkbox' ? checked : value;
    
    // Convert numeric fields to numbers, but allow empty values for better UX
    if (name === 'priority' || name === 'chunk_size_seconds' || name === 'max_agents') {
      // Allow empty string during editing, convert to number otherwise
      convertedValue = value === '' ? '' : parseInt(value) || 0;
    }

    // Blank means "let the remaining budget decide", which is a real setting
    // rather than zero — so this cannot collapse to 0 the way max_agents does.
    if (name === 'cloud_max_instances') {
      convertedValue = value === '' ? undefined : Math.max(1, parseInt(value) || 1);
    }
    
    setFormData(prev => ({
      ...prev,
      [name]: convertedValue
    }));
  };

  // Handle field blur to ensure numeric fields have valid values
  const handleBlur = (e: React.FocusEvent<HTMLInputElement>) => {
    const { name, value } = e.target;
    
    if (name === 'priority') {
      // If priority is empty on blur, set it to default 10
      if (value === '' || isNaN(parseInt(value))) {
        setFormData(prev => ({
          ...prev,
          priority: 10
        }));
      }
    } else if (name === 'chunk_size_seconds') {
      // If chunk_size_seconds is empty on blur, set it to system default
      if (value === '' || isNaN(parseInt(value))) {
        setFormData(prev => ({
          ...prev,
          chunk_size_seconds: defaultChunkDuration
        }));
      }
    }
  };

  // Handle select changes
  const handleSelectChange = (e: SelectChangeEvent<unknown>, name: string) => {
    const value = e.target.value;
    
    // If changing attack mode, we need to reset certain fields based on the new mode
    if (name === 'attack_mode') {
      const newAttackMode = value as AttackMode;
      
      // Prepare updates based on the new attack mode
      const updates: Partial<typeof formData> = {
        attack_mode: newAttackMode
      };
      
      // Reset wordlist selection based on attack mode
      if (newAttackMode === AttackMode.Straight || 
          newAttackMode === AttackMode.HybridWordlistMask || 
          newAttackMode === AttackMode.HybridMaskWordlist) {
        // For modes requiring exactly one wordlist, keep only the first selected if any
        updates.wordlist_ids = formData.wordlist_ids.length > 0 ? [formData.wordlist_ids[0]] : [];
      } else if (newAttackMode === AttackMode.Combination) {
        // For combination mode, initialize separate wordlist selectors
        if (formData.wordlist_ids.length > 0) {
          setFirstWordlist(formData.wordlist_ids[0].toString());
          setSecondWordlist(formData.wordlist_ids.length > 1 ? formData.wordlist_ids[1].toString() : formData.wordlist_ids[0].toString());
        } else {
          // Start with empty selections to show placeholders
          setFirstWordlist('');
          setSecondWordlist('');
        }
        
        // Initialize wordlist_ids based on the above selections
        updates.wordlist_ids = [parseInt(firstWordlist), parseInt(secondWordlist)].filter(id => !isNaN(id));
      } else if (newAttackMode === AttackMode.BruteForce) {
        // Brute force doesn't use wordlists
        updates.wordlist_ids = [];
      }
      
      // Reset rules selection based on attack mode
      if (newAttackMode !== AttackMode.Straight) {
        // Only straight mode uses rules
        updates.rule_ids = [];
      }
      
      // Update form data with the new values
      setFormData(prev => ({
        ...prev,
        ...updates
      }));
    } else if (name === 'firstWordlist') {
      // Update the first wordlist for combination mode
      setFirstWordlist(value as string);
      // Update the wordlist_ids array
      const newWordlistIds = [parseInt(value as string), parseInt(secondWordlist)].filter(id => !isNaN(id));
      setFormData(prev => ({
        ...prev,
        wordlist_ids: newWordlistIds
      }));
    } else if (name === 'secondWordlist') {
      // Update the second wordlist for combination mode
      setSecondWordlist(value as string);
      // Update the wordlist_ids array
      const newWordlistIds = [parseInt(firstWordlist), parseInt(value as string)].filter(id => !isNaN(id));
      setFormData(prev => ({
        ...prev,
        wordlist_ids: newWordlistIds
      }));
    } else {
      // For other fields, just update the value
      setFormData(prev => ({
        ...prev,
        [name]: value
      }));
    }
  };

  // Handle multi-select changes
  const handleMultiSelectChange = (e: SelectChangeEvent<number[]>, name: string) => {
    const value = e.target.value as number[];
    
    // Apply special rules based on attack mode for wordlist and rule selection
    if (name === 'wordlist_ids') {
      // Enforce wordlist limits based on attack mode
      if (formData.attack_mode === AttackMode.Straight || 
          formData.attack_mode === AttackMode.HybridWordlistMask || 
          formData.attack_mode === AttackMode.HybridMaskWordlist) {
        // These modes require exactly one wordlist
        setFormData(prev => ({
          ...prev,
          wordlist_ids: value.slice(0, 1)
        }));
      } else if (formData.attack_mode === AttackMode.Combination) {
        // Combination mode requires exactly two wordlists
        setFormData(prev => ({
          ...prev,
          wordlist_ids: value.slice(0, 2)
        }));
      } else if (formData.attack_mode === AttackMode.BruteForce) {
        // Brute force doesn't use wordlists
        setFormData(prev => ({
          ...prev,
          wordlist_ids: []
        }));
      } else {
        // Default behavior for other modes
        setFormData(prev => ({
          ...prev,
          wordlist_ids: value
        }));
      }
    } else if (name === 'rule_ids') {
      // Rule selection only matters for certain attack modes
      if (formData.attack_mode === AttackMode.Straight) {
        // Straight mode can use rules
        setFormData(prev => ({
          ...prev,
          rule_ids: value
        }));
      } else {
        // Other modes don't use rules
        setFormData(prev => ({
          ...prev,
          rule_ids: []
        }));
      }
    }
  };

  // Validate form based on attack mode
  const validateForm = (): boolean => {
    if (!formData.name.trim()) {
      setError(t('presetJobs.form.errors.nameRequired') as string);
      return false;
    }

    if (!formData.binary_version) {
      setError(t('presetJobs.form.errors.binaryVersionRequired') as string);
      return false;
    }

    // Attack mode specific validation
    switch (formData.attack_mode) {
      case AttackMode.Straight:
        if (formData.wordlist_ids.length !== 1) {
          setError(t('presetJobs.form.errors.straightModeWordlist') as string);
          return false;
        }
        break;

      case AttackMode.Combination:
        if (formData.wordlist_ids.length !== 2) {
          setError(t('presetJobs.form.errors.combinationModeWordlists') as string);
          return false;
        }
        // Also check that both dropdown selections are made
        if (firstWordlist === '' || secondWordlist === '') {
          setError(t('presetJobs.form.errors.selectBothWordlists') as string);
          return false;
        }
        break;

      case AttackMode.BruteForce:
        if (!formData.mask) {
          setError(t('presetJobs.form.errors.bruteForceModeMask') as string);
          return false;
        }
        break;

      case AttackMode.HybridWordlistMask:
      case AttackMode.HybridMaskWordlist:
        if (formData.wordlist_ids.length !== 1) {
          setError(t('presetJobs.form.errors.hybridModeWordlist') as string);
          return false;
        }
        if (!formData.mask) {
          setError(t('presetJobs.form.errors.hybridModeMask') as string);
          return false;
        }
        break;

      case AttackMode.Association:
        setError(t('presetJobs.form.errors.associationModeNotImplemented') as string);
        return false;
    }

    return true;
  };

  // Handle form submission
  const handleSubmit = async (e: React.FormEvent) => {
    e.preventDefault();
    
    // For combination attack, ensure the wordlist_ids array is up to date
    if (formData.attack_mode === AttackMode.Combination) {
      // Update the formData with the current wordlist selections
      setFormData(prev => ({
        ...prev,
        wordlist_ids: [parseInt(firstWordlist), parseInt(secondWordlist)]
      }));
    }
    
    if (!validateForm()) {
      return;
    }
    
    setSubmitting(true);
    setError(null);
    setSuccessMessage(null);

    // Debug logging
    console.log('Submitting form data:', JSON.stringify(formData, null, 2));
    
    // Prepare form data for submission, applying defaults for empty fields.
    // Engine/engine_options are stripped while the John gate is off so the
    // request stays byte-identical to the pre-John behavior; they are attached
    // only when John is enabled.
    const { engine, engine_options, ...rest } = formData;
    const submissionData: any = {
      ...rest,
      priority: formData.priority === '' ? 10 : (typeof formData.priority === 'string' ? parseInt(formData.priority) || 10 : formData.priority)
    };
    if (johnEnabled) {
      submissionData.engine = engine;
      submissionData.engine_options = engine === 'john'
        ? { john_compute: engine_options?.john_compute || 'auto' }
        : {};
    }

    try {
      if (isEditing && presetJobId) {
        console.log('Updating preset job:', presetJobId);
        // Type casting to handle the mismatch in types
        await updatePresetJob(presetJobId, submissionData as any);
        setSuccessMessage(t('presetJobs.form.messages.updateSuccess') as string);
      } else {
        console.log('Creating new preset job');
        // Type casting to handle the mismatch in types
        await createPresetJob(submissionData as any);
        setSuccessMessage(t('presetJobs.form.messages.createSuccess') as string);
        // Reset form after successful creation
        setFormData(getInitialFormState(defaultChunkDuration));
        // Navigate back to the preset jobs list
        setTimeout(() => {
          navigate('/admin/preset-jobs');
        }, 1500);
      }
    } catch (err) {
      console.error('Error submitting form:', err);
      setError(
        (err as any).response?.data?.error ||
        (typeof (err as any).response?.data === 'string' ? (err as any).response.data : null) ||
        t('presetJobs.form.errors.saveFailed') as string
      );
    } finally {
      setSubmitting(false);
    }
  };

  if (loading) {
    return (
      <Box display="flex" justifyContent="center" alignItems="center" height="60vh">
        <CircularProgress />
      </Box>
    );
  }

  // Determine if rules should be disabled based on attack mode
  const isRulesDisabled = formData.attack_mode !== AttackMode.Straight;
  
  // Determine if wordlists should be disabled based on attack mode
  const isWordlistsDisabled = formData.attack_mode === AttackMode.BruteForce;
  
  // Determine if mask input should be shown
  const showMaskInput = formData.attack_mode === AttackMode.BruteForce || 
                        formData.attack_mode === AttackMode.HybridWordlistMask || 
                        formData.attack_mode === AttackMode.HybridMaskWordlist;

  // Get the maximum number of wordlists allowed for current mode
  const getMaxWordlists = () => {
    switch (formData.attack_mode) {
      case AttackMode.Straight:
      case AttackMode.HybridWordlistMask:
      case AttackMode.HybridMaskWordlist:
        return 1;
      case AttackMode.Combination:
        return 2;
      default:
        return 0;
    }
  };

  return (
    <Box sx={{ p: 3 }}>
      <Box component="form" onSubmit={handleSubmit} sx={{ maxWidth: 800, mx: 'auto' }}>
        <Typography variant="h4" gutterBottom>
          {isEditing ? t('presetJobs.form.editTitle') as string : t('presetJobs.form.createTitle') as string}
        </Typography>

      {error && (
        <Alert severity="error" sx={{ mb: 2 }}>
          {error}
        </Alert>
      )}

      {successMessage && (
        <Alert severity="success" sx={{ mb: 2 }}>
          {successMessage}
        </Alert>
      )}

      <Grid container spacing={2}>
        {/* Basic Info */}
        <Grid item xs={12}>
          <TextField
            name="name"
            label={t('presetJobs.form.fields.jobName') as string}
            value={formData.name}
            onChange={handleChange}
            fullWidth
            required
            margin="normal"
          />
        </Grid>

        {/* Engine selector — only when the John gate is on. With it off this is
            not rendered and the engine is implicitly hashcat, so the form is
            identical to pre-John. Selecting John restricts the attack modes to
            wordlist (Straight) and mask (Brute Force). */}
        {johnEnabled && (
          <Grid item xs={12} sm={isJohn ? 6 : 12}>
            <FormControl fullWidth margin="normal">
              <InputLabel id="engine-label">{t('presetJobs.form.fields.engine') as string}</InputLabel>
              <Select
                labelId="engine-label"
                name="engine"
                value={formData.engine ?? 'hashcat'}
                onChange={(e) => {
                  const newEngine = e.target.value as EngineId;
                  setFormData(prev => {
                    const next = { ...prev, engine: newEngine };
                    if (newEngine === 'john') {
                      // John runs only Straight (wordlist) / Brute Force (mask).
                      if (next.attack_mode !== AttackMode.Straight &&
                          next.attack_mode !== AttackMode.BruteForce) {
                        next.attack_mode = AttackMode.Straight;
                        next.rule_ids = [];
                      }
                      // John does not support mask increment this release; force
                      // it off so a previously-chosen value isn't submitted.
                      next.increment_mode = 'off';
                    }
                    return next;
                  });
                }}
                label={t('presetJobs.form.fields.engine') as string}
              >
                <MenuItem value="hashcat">{t('presetJobs.form.engines.hashcat') as string}</MenuItem>
                <MenuItem value="john">{t('presetJobs.form.engines.john') as string}</MenuItem>
              </Select>
              <FormHelperText>{t('presetJobs.form.helperText.engine') as string}</FormHelperText>
            </FormControl>
          </Grid>
        )}

        {/* John compute preference (auto/cpu/opencl) — John only. */}
        {isJohn && (
          <Grid item xs={12} sm={6}>
            <FormControl fullWidth margin="normal">
              <InputLabel id="john-compute-label">{t('presetJobs.form.fields.johnCompute') as string}</InputLabel>
              <Select
                labelId="john-compute-label"
                value={formData.engine_options?.john_compute ?? 'auto'}
                onChange={(e) => setFormData(prev => ({
                  ...prev,
                  engine_options: { ...prev.engine_options, john_compute: e.target.value as JohnCompute }
                }))}
                label={t('presetJobs.form.fields.johnCompute') as string}
              >
                <MenuItem value="auto">{t('presetJobs.form.johnCompute.auto') as string}</MenuItem>
                <MenuItem value="cpu">{t('presetJobs.form.johnCompute.cpu') as string}</MenuItem>
                <MenuItem value="opencl">{t('presetJobs.form.johnCompute.opencl') as string}</MenuItem>
              </Select>
              <FormHelperText>{t('presetJobs.form.helperText.johnCompute') as string}</FormHelperText>
            </FormControl>
          </Grid>
        )}

        {/* Attack Mode */}
        <Grid item xs={12}>
          <FormControl fullWidth margin="normal" required>
            <InputLabel id="attack-mode-label">{t('presetJobs.form.fields.attackMode') as string}</InputLabel>
            <Select
              labelId="attack-mode-label"
              name="attack_mode"
              value={formData.attack_mode}
              onChange={(e) => handleSelectChange(e, 'attack_mode')}
              label={t('presetJobs.form.fields.attackMode') as string}
            >
              <MenuItem value={AttackMode.Straight}>{attackModeInfo[AttackMode.Straight].name}</MenuItem>
              {!isJohn && <MenuItem value={AttackMode.Combination}>{attackModeInfo[AttackMode.Combination].name}</MenuItem>}
              <MenuItem value={AttackMode.BruteForce}>{attackModeInfo[AttackMode.BruteForce].name}</MenuItem>
              {!isJohn && <MenuItem value={AttackMode.HybridWordlistMask}>{attackModeInfo[AttackMode.HybridWordlistMask].name}</MenuItem>}
              {!isJohn && <MenuItem value={AttackMode.HybridMaskWordlist}>{attackModeInfo[AttackMode.HybridMaskWordlist].name}</MenuItem>}
              {!isJohn && <MenuItem value={AttackMode.Association} disabled>{attackModeInfo[AttackMode.Association].name}</MenuItem>}
            </Select>
            <FormHelperText>{currentModeInfo.description}</FormHelperText>
          </FormControl>
        </Grid>

        {/* Attack Mode Info Card */}
        <Grid item xs={12}>
          <Paper
            elevation={0}
            sx={{
              p: 2,
              backgroundColor: 'action.hover',
              borderRadius: 1
            }}
          >
            <Typography variant="subtitle2" gutterBottom>
              {t('presetJobs.form.attackModeRequirements') as string}
            </Typography>
            <Typography variant="body2">• {t('presetJobs.form.fields.wordlists') as string}: {currentModeInfo.wordlistRequirement}</Typography>
            <Typography variant="body2">• {t('presetJobs.form.fields.rules') as string}: {currentModeInfo.rulesRequirement}</Typography>
            <Typography variant="body2">• {t('presetJobs.form.fields.mask') as string}: {currentModeInfo.maskRequirement}</Typography>
          </Paper>
        </Grid>

        {/* Binary Version */}
        <Grid item xs={12} sm={6}>
          <BinaryVersionSelector
            value={formData.binary_version}
            onChange={(value) => setFormData(prev => ({ ...prev, binary_version: value }))}
            required
            engine={isJohn ? 'john' : undefined}
            helperText={t('presetJobs.form.helperText.binaryVersion') as string}
          />
        </Grid>

        {/* Job Configuration */}
        <Grid item xs={12} sm={6}>
          <TextField
            name="priority"
            label={t('presetJobs.form.fields.priority') as string}
            type="number"
            value={formData.priority}
            onChange={handleChange}
            fullWidth
            margin="normal"
            inputProps={{ min: 0, max: maxPriority }}
            placeholder="10"
            helperText={t('presetJobs.form.helperText.priority', { maxPriority: maxPriority.toLocaleString() }) as string}
          />
        </Grid>

        {/* Mask Input - only show for certain attack modes */}
        {showMaskInput && (
          <Grid item xs={12}>
            <TextField
              name="mask"
              label={t('presetJobs.form.fields.maskPattern') as string}
              value={formData.mask || ''}
              onChange={handleChange}
              fullWidth
              required
              margin="normal"
              placeholder="?u?l?l?l?d?d?d?d"
              helperText={
                <span>
                  {t('presetJobs.form.helperText.maskPattern') as string}
                  <Tooltip title={t('presetJobs.form.helperText.maskPatternExamples') as string}>
                    <span style={{ marginLeft: 8, cursor: 'help' }}>i</span>
                  </Tooltip>
                </span>
              }
            />
          </Grid>
        )}

        {/* Custom Charsets - only show for mask-based attack modes */}
        {showMaskInput && (
          <Grid item xs={12}>
            <CharsetInputs
              customCharsets={formData.custom_charsets || {}}
              charsetFileIds={formData.custom_charset_file_ids || {}}
              onChange={(charsets, fileIds) => setFormData(prev => ({
                ...prev,
                custom_charsets: Object.keys(charsets).length > 0 ? charsets : null,
                custom_charset_file_ids: fileIds && Object.keys(fileIds).length > 0 ? fileIds : null
              }))}
              mask={formData.mask || ''}
              savedCharsets={savedCharsets}
              hexCharset={formData.hex_charset}
              onHexCharsetChange={(hex) => setFormData(prev => ({ ...prev, hex_charset: hex }))}
            />
          </Grid>
        )}

        {/* Increment Mode - only show for mask-based attack modes.
            Hidden for John: mask increment is unsupported this release. */}
        {showMaskInput && !isJohn && (
          <>
            <Grid item xs={12}>
              <FormControl fullWidth margin="normal">
                <InputLabel id="increment-mode-label">{t('presetJobs.form.fields.incrementMode') as string}</InputLabel>
                <Select
                  labelId="increment-mode-label"
                  name="increment_mode"
                  value={formData.increment_mode}
                  onChange={(e) => setFormData({...formData, increment_mode: e.target.value as string})}
                  label={t('presetJobs.form.fields.incrementMode') as string}
                >
                  <MenuItem value="off">{t('presetJobs.form.incrementModes.off') as string}</MenuItem>
                  <MenuItem value="increment">{t('presetJobs.form.incrementModes.increment') as string}</MenuItem>
                  <MenuItem value="increment_inverse">{t('presetJobs.form.incrementModes.incrementInverse') as string}</MenuItem>
                </Select>
                <FormHelperText>
                  {t('presetJobs.form.helperText.incrementMode') as string}
                </FormHelperText>
              </FormControl>
            </Grid>

            {formData.increment_mode !== 'off' && (
              <Grid item xs={12}>
                <Grid container spacing={2}>
                  <Grid item xs={6}>
                    <TextField
                      name="increment_min"
                      label={t('presetJobs.form.fields.incrementMin') as string}
                      type="number"
                      value={formData.increment_min ?? ''}
                      onChange={(e) => setFormData(prev => ({
                        ...prev,
                        increment_min: e.target.value ? parseInt(e.target.value, 10) : undefined
                      }))}
                      fullWidth
                      margin="normal"
                      inputProps={{ min: 1 }}
                      helperText={t('presetJobs.form.helperText.incrementMin') as string}
                    />
                  </Grid>
                  <Grid item xs={6}>
                    <TextField
                      name="increment_max"
                      label={t('presetJobs.form.fields.incrementMax') as string}
                      type="number"
                      value={formData.increment_max ?? ''}
                      onChange={(e) => setFormData(prev => ({
                        ...prev,
                        increment_max: e.target.value ? parseInt(e.target.value, 10) : undefined
                      }))}
                      fullWidth
                      margin="normal"
                      inputProps={{ min: 1 }}
                      helperText={t('presetJobs.form.helperText.incrementMax') as string}
                    />
                  </Grid>
                </Grid>
              </Grid>
            )}
          </>
        )}

        {/* Wordlists - Special handling for Combination mode */}
        {formData.attack_mode === AttackMode.Combination ? (
          <Grid item xs={12}>
            <Typography variant="subtitle2" gutterBottom>
              {t('presetJobs.form.wordlistSelectionCombination') as string}
            </Typography>
            <Grid container spacing={2}>
              <Grid item xs={12} sm={6}>
                <FormControl fullWidth margin="normal" required>
                  <InputLabel id="first-wordlist-label" shrink>{t('presetJobs.form.fields.firstWordlist') as string}</InputLabel>
                  <Select
                    labelId="first-wordlist-label"
                    value={firstWordlist}
                    onChange={(e) => handleSelectChange(e, 'firstWordlist')}
                    label={t('presetJobs.form.fields.firstWordlist') as string}
                    displayEmpty
                  >
                    <MenuItem value="" disabled>
                      <em>{t('presetJobs.form.selectFirstWordlist') as string}</em>
                    </MenuItem>
                    {wordlists.map((wordlist) => (
                      <MenuItem key={`first-${wordlist.id}`} value={wordlist.id}>
                        {wordlist.name}
                      </MenuItem>
                    ))}
                  </Select>
                  <FormHelperText>{t('presetJobs.form.helperText.firstWordlist') as string}</FormHelperText>
                </FormControl>
              </Grid>
              <Grid item xs={12} sm={6}>
                <FormControl fullWidth margin="normal" required>
                  <InputLabel id="second-wordlist-label" shrink>{t('presetJobs.form.fields.secondWordlist') as string}</InputLabel>
                  <Select
                    labelId="second-wordlist-label"
                    value={secondWordlist}
                    onChange={(e) => handleSelectChange(e, 'secondWordlist')}
                    label={t('presetJobs.form.fields.secondWordlist') as string}
                    displayEmpty
                  >
                    <MenuItem value="" disabled>
                      <em>{t('presetJobs.form.selectSecondWordlist') as string}</em>
                    </MenuItem>
                    {wordlists.map((wordlist) => (
                      <MenuItem key={`second-${wordlist.id}`} value={wordlist.id}>
                        {wordlist.name}
                      </MenuItem>
                    ))}
                  </Select>
                  <FormHelperText>{t('presetJobs.form.helperText.secondWordlist') as string}</FormHelperText>
                </FormControl>
              </Grid>
            </Grid>
          </Grid>
        ) : (
          /* Regular wordlist selection for other attack modes */
          <Grid item xs={12}>
            <FormControl
              fullWidth
              margin="normal"
              required={!isWordlistsDisabled}
              error={!isWordlistsDisabled && formData.wordlist_ids.length !== getMaxWordlists()}
              disabled={isWordlistsDisabled}
            >
              <InputLabel id="wordlist-label">{t('presetJobs.form.fields.wordlists') as string}</InputLabel>
              <Select
                labelId="wordlist-label"
                multiple
                value={formData.wordlist_ids}
                onChange={(e) => handleMultiSelectChange(e as SelectChangeEvent<number[]>, 'wordlist_ids')}
                input={<OutlinedInput label={t('presetJobs.form.fields.wordlists') as string} />}
                renderValue={(selected) => (
                  <Box sx={{ display: 'flex', flexWrap: 'wrap', gap: 0.5 }}>
                    {(selected as number[]).map((id) => {
                      const wordlist = wordlists.find(w => w.id === id);
                      return (
                        <Chip key={id} label={wordlist?.name || id} />
                      );
                    })}
                  </Box>
                )}
                MenuProps={MenuProps}
              >
                {wordlists.map((wordlist) => (
                  <MenuItem
                    key={wordlist.id}
                    value={wordlist.id}
                    disabled={
                      formData.wordlist_ids.length >= getMaxWordlists() &&
                      !formData.wordlist_ids.includes(wordlist.id)
                    }
                  >
                    {wordlist.name}
                  </MenuItem>
                ))}
              </Select>
              <FormHelperText>
                {isWordlistsDisabled ?
                  t('presetJobs.form.helperText.wordlistsNotUsed') as string :
                  t('presetJobs.form.helperText.selectWordlists', { count: getMaxWordlists() }) as string
                }
              </FormHelperText>
            </FormControl>
            {!isWordlistsDisabled && (
              <Alert severity="info" sx={{ mt: 1 }}>
                {t('presetJobs.form.helperText.prefilteredWordlistHint') as string}
              </Alert>
            )}
          </Grid>
        )}

        {/* Rules - Single select (only one rule file supported) */}
        <Grid item xs={12}>
          <FormControl
            fullWidth
            margin="normal"
            disabled={isRulesDisabled}
          >
            <InputLabel id="rules-label">{t('presetJobs.form.fields.ruleOptional') as string}</InputLabel>
            <Select
              labelId="rules-label"
              value={isRulesDisabled || formData.rule_ids.length === 0 ? '' : formData.rule_ids[0]}
              onChange={(e) => {
                const value = e.target.value;
                setFormData(prev => ({
                  ...prev,
                  rule_ids: value ? [value as number] : []
                }));
              }}
              label={t('presetJobs.form.fields.ruleOptional') as string}
            >
              <MenuItem value="">
                <em>{t('common.none') as string}</em>
              </MenuItem>
              {engineFilteredRules.map((rule) => (
                <MenuItem key={rule.id} value={rule.id}>
                  {rule.name}
                </MenuItem>
              ))}
            </Select>
            <FormHelperText>
              {isRulesDisabled ?
                t('presetJobs.form.helperText.rulesNotUsed') as string :
                t('presetJobs.form.helperText.selectRule') as string
              }
            </FormHelperText>
          </FormControl>
        </Grid>

        <Grid item xs={12} sm={6}>
          <TextField
            name="chunk_size_seconds"
            label={t('presetJobs.form.fields.chunkSize') as string}
            type="number"
            value={formData.chunk_size_seconds}
            onChange={handleChange}
            onBlur={handleBlur}
            fullWidth
            margin="normal"
            inputProps={{ min: 60 }}
            helperText={t('presetJobs.form.helperText.chunkSize') as string}
          />
        </Grid>

        <Grid item xs={12} sm={6}>
          <TextField
            name="max_agents"
            label={t('presetJobs.form.fields.maxAgents') as string}
            type="number"
            value={formData.max_agents || 0}
            onChange={handleChange}
            fullWidth
            margin="normal"
            inputProps={{ min: 0, max: maxAgentsLimit > 0 ? maxAgentsLimit : undefined }}
            helperText={
              maxAgentsLimit > 0
                ? (t('presetJobs.form.helperText.maxAgentsLimited', { limit: maxAgentsLimit }) as string)
                : (t('presetJobs.form.helperText.maxAgents') as string)
            }
          />
        </Grid>

        {/* Cloud burst. Deliberately capped separately from Max Agents: a rented
            instance is dedicated to one job and paid for by its client, so it
            must not consume the shared on-prem fairness budget. */}
        <Grid item xs={12} sm={6}>
          <FormControlLabel
            control={
              <Checkbox
                name="cloud_burst_enabled"
                checked={formData.cloud_burst_enabled || false}
                onChange={handleChange}
              />
            }
            label={t('presetJobs.form.fields.cloudBurstEnabled') as string}
          />
          <FormHelperText>
            {t('presetJobs.form.helperText.cloudBurstEnabled') as string}
          </FormHelperText>
        </Grid>

        {/* Peer-host consent, separate from the burst toggle: bursting is
            about spending money, this is about whose machine the client's
            hashes land on. Jobs created from this preset inherit the value. */}
        {formData.cloud_burst_enabled && (
          <Grid item xs={12}>
            <FormControlLabel
              control={
                <Checkbox
                  name="cloud_allow_community_hosts"
                  checked={formData.cloud_allow_community_hosts || false}
                  onChange={handleChange}
                />
              }
              label={t('presetJobs.form.fields.cloudAllowCommunityHosts') as string}
            />
            <Alert severity="warning" sx={{ mt: 1 }}>
              {t('presetJobs.form.helperText.cloudAllowCommunityHosts') as string}
            </Alert>
          </Grid>
        )}

        {formData.cloud_burst_enabled && (
          <Grid item xs={12} sm={6}>
            <TextField
              name="cloud_max_instances"
              label={t('presetJobs.form.fields.cloudMaxInstances') as string}
              type="number"
              value={formData.cloud_max_instances ?? ''}
              onChange={handleChange}
              fullWidth
              margin="normal"
              inputProps={{ min: 1 }}
              helperText={t('presetJobs.form.helperText.cloudMaxInstances') as string}
            />
          </Grid>
        )}

        {/* Checkboxes */}
        <Grid item xs={12}>
          <FormControlLabel
            control={
              <Checkbox
                name="allow_high_priority_override"
                checked={formData.allow_high_priority_override || false}
                onChange={handleChange}
              />
            }
            label={t('presetJobs.form.fields.allowHighPriorityOverride') as string}
          />
          <FormHelperText>
            {t('presetJobs.form.helperText.allowHighPriorityOverride') as string}
          </FormHelperText>
        </Grid>

        {/* Additional Hashcat Arguments */}
        <Grid item xs={12}>
          <TextField
            name="additional_args"
            label={t('presetJobs.form.fields.additionalArgs', 'Additional Hashcat Arguments')}
            value={formData.additional_args || ''}
            onChange={handleChange}
            fullWidth
            margin="normal"
            placeholder="e.g., -w 4 -O --force"
            helperText={t('presetJobs.form.helperText.additionalArgs', 'Extra hashcat flags for this job. Agent-level flags take priority on conflicts.')}
          />
        </Grid>

        {/* Submit Button */}
        <Grid item xs={12}>
          <Button
            type="submit"
            variant="contained"
            color="primary"
            disabled={submitting}
            sx={{ mt: 2 }}
          >
            {submitting ? <CircularProgress size={24} /> : (isEditing ? t('presetJobs.form.updateJob') as string : t('presetJobs.form.createJob') as string)}
          </Button>

          <Button
            variant="outlined"
            onClick={() => navigate('/admin/preset-jobs')}
            sx={{ mt: 2, ml: 2 }}
            disabled={submitting}
          >
            {t('common.cancel') as string}
          </Button>
        </Grid>
      </Grid>
      </Box>
    </Box>
  );
};

export default PresetJobFormPage; 